package read

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	contract "github.com/StealthCat/FlowWatch/contracts/api"
)

// ClickHouse reads one explicitly configured exporter through the retention view.
type ClickHouse struct {
	endpoint, user, password string
	retention                time.Duration
	client                   *http.Client
	grant                    grantCheck
}

func NewClickHouse(endpoint, user, password string, retention time.Duration) (*ClickHouse, error) {
	return NewClickHouseWithCA(endpoint, user, password, retention, nil)
}

// NewClickHouseWithCA pins HTTPS trust to the supplied PEM roots. The
// transport uses the URL host for certificate verification. No proxy or
// redirects. Only literal loopback endpoints may use plaintext.
func NewClickHouseWithCA(endpoint, user, password string, retention time.Duration, roots []byte) (*ClickHouse, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || endpoint != u.Scheme+"://"+u.Host ||
		user == "" || password == "" || retention < 2*time.Hour || retention > 24*time.Hour || retention%time.Hour != 0 {
		return nil, unavailable
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || port == 0 {
		return nil, unavailable
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if ip.IsValid() && (ip.Zone() != "" || ip.Is4In6() || !(ip.IsLoopback() || ip.IsPrivate())) {
		return nil, unavailable
	}
	tr := &http.Transport{DisableCompression: true, MaxConnsPerHost: 4, IdleConnTimeout: time.Minute}
	switch u.Scheme {
	case "http":
		if !ip.IsLoopback() || roots != nil {
			return nil, unavailable
		}
	case "https":
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(roots) {
			return nil, unavailable
		}
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
		// Inspect each actual dial destination after resolution, including
		// reconnects after a service address changes.
		dialer := &net.Dialer{ControlContext: func(_ context.Context, _, addr string, _ syscall.RawConn) error {
			return checkDestination(addr, ip.IsLoopback())
		}}
		tr.DialContext = dialer.DialContext
	default:
		return nil, unavailable
	}
	return &ClickHouse{endpoint, user, password, retention, &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, labGrant()}, nil
}

func checkDestination(addr string, allowLoopback bool) error {
	a, err := netip.ParseAddrPort(addr)
	ip := a.Addr().Unmap()
	if err != nil || ip.Zone() != "" || !(ip.IsPrivate() || allowLoopback && ip.IsLoopback()) {
		return unavailable
	}
	return nil
}

type filter struct {
	Address                                 []string
	Src                                     []string `json:"src_addr"`
	Dst                                     []string `json:"dst_addr"`
	Family, Protocol, Port, Interface, VLAN []uint64
	SrcPort                                 []uint64 `json:"src_port"`
	DstPort                                 []uint64 `json:"dst_port"`
	Direction                               []string
}

// Compile only constant column names and operators. All parameter values travel
// in multipart form fields. A missing nullable field cannot satisfy a filter.
func (f filter) predicate(params map[string]string) string {
	bind := func(v, kind string) string {
		k := "p" + strconv.Itoa(len(params))
		params[k] = v
		return "{" + k + ":" + kind + "}"
	}
	var terms []string
	anyOf := func(alts []string) {
		if len(alts) > 0 {
			terms = append(terms, "("+strings.Join(alts, " OR ")+")")
		}
	}
	number := func(values []uint64, cols ...string) {
		var alts []string
		for _, v := range values {
			param := bind(strconv.FormatUint(v, 10), "UInt64")
			for _, col := range cols {
				alts = append(alts, col+" = "+param)
			}
		}
		anyOf(alts)
	}
	number(f.Family, "family")
	number(f.Protocol, "protocol")
	number(f.Port, "src_port", "dst_port")
	number(f.SrcPort, "src_port")
	number(f.DstPort, "dst_port")
	number(f.Interface, "ingress_interface", "egress_interface")
	number(f.VLAN, "ingress_vlan", "egress_vlan")
	var directions []string
	for _, d := range f.Direction {
		directions = append(directions, "toString(direction) = "+bind(d, "String"))
	}
	anyOf(directions)
	addresses := func(values []string, cols ...string) {
		var alts []string
		for _, v := range values {
			prefix, _ := contract.ParsePrefix(v) // checked by CheckRequest
			fam := "6"
			if prefix.Addr().Is4() {
				fam = "4"
				prefix = netip.PrefixFrom(netip.AddrFrom16(prefix.Addr().As16()), 96+prefix.Bits())
			}
			param := bind(prefix.String(), "String")
			for _, col := range cols {
				alts = append(alts, "(family = "+fam+" AND isIPAddressInRange(toString("+col+"), "+param+"))")
			}
		}
		anyOf(alts)
	}
	addresses(f.Address, "src_addr", "dst_addr")
	addresses(f.Src, "src_addr")
	addresses(f.Dst, "dst_addr")
	if len(terms) == 0 {
		return "1"
	}
	return strings.Join(terms, " AND ")
}

// Keep observation times for coverage even when no rows match a filter.
// Refuse oversized slices instead of returning partial totals.
const maxEvents = 50000

// Both projections have one row per source event. Do not move the predicate
// into WHERE: coverage and the refusal limit apply before filtering.
const selectFlows = `SELECT toUnixTimestamp64Nano(observed_at) AS observed_ns,
 toUInt8(ifNull(%s, 0)) AS selected, bytes_delta, packets_delta, sampling,
 family, src_addr, dst_addr, protocol, dst_port,
 ingress_interface, egress_interface, ingress_vlan, egress_vlan%s
 FROM flowwatch.live_flows
 WHERE exporter_id = {source:UUID}
 AND observed_at >= fromUnixTimestamp64Nano({start:Int64})
 AND observed_at < fromUnixTimestamp64Nano({end:Int64})
 LIMIT %d SETTINGS max_execution_time=10, max_result_bytes=67108864,
 result_overflow_mode='throw', output_format_json_quote_64bit_integers=1 FORMAT JSONCompactEachRow`

const listColumns = `, toUnixTimestamp64Nano(received_at) AS received_ns, observed_from,
 session_id, observation_domain, toUnixTimestamp(export_at) AS exported,
 sequence, set_index, record_index,
 toUnixTimestamp64Nano(start_utc) AS start_ns, toUnixTimestamp64Nano(end_utc) AS end_ns,
 src_port, bytes_total, packets_total, direction, nat_evidence, sampling_legacy_interval,
 sampling_legacy_algorithm, sampling_selector_algorithm, sampling_packet_interval, sampling_packet_space,
 unknown_fields, unsupported_fields`

func (c *ClickHouse) read(ctx context.Context, source string, q request, binding grantID) ([]flow, error) {
	if !binding.policyBound || binding.revision == 0 {
		return nil, unavailable
	}
	if q.Entity.Value != "" {
		q.Filter.Address = []string{q.Entity.Value}
	}
	params := map[string]string{
		"source": source[:8] + "-" + source[8:12] + "-" + source[12:16] + "-" + source[16:20] + "-" + source[20:],
		"start":  strconv.FormatInt(q.Range.From.UnixNano(), 10), "end": strconv.FormatInt(q.Range.To.UnixNano(), 10),
	}
	extra := ""
	if q.Dimension == "" && q.Entity.Value == "" {
		extra = listColumns
	}
	res, err := c.post(ctx, fmt.Sprintf(selectFlows, q.Filter.predicate(params), extra, maxEvents+1), params, &binding)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	return decodeRows(ctx, res, source, q, extra)
}

func (c *ClickHouse) post(ctx context.Context, sql string, params map[string]string, binding *grantID) (*http.Response, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("query", sql)
	for name, v := range params {
		form.WriteField("param_"+name, v)
	}
	form.Close()
	req, err := http.NewRequestWithContext(ctx, "POST", c.endpoint, &body)
	if err != nil {
		return nil, unavailable
	}
	req.SetBasicAuth(c.user, c.password)
	req.Header.Set("Content-Type", form.FormDataContentType())
	hold, err := c.acquire(ctx, *binding)
	if err != nil {
		return nil, unavailable
	}
	*binding = hold.id
	res, err := c.client.Do(req)
	if end := hold.finish(err == nil); end != nil || err != nil {
		if res != nil {
			res.Body.Close()
		}
		return nil, unavailable
	}
	if res.StatusCode != 200 || res.Header.Get("X-ClickHouse-Exception-Code") != "" {
		res.Body.Close()
		return nil, unavailable
	}
	return res, nil
}

func decodeRows(ctx context.Context, res *http.Response, source string, q request, extra string) ([]flow, error) {
	var out []flow
	row := make(compactRow, 0, fullWidth)
	scan := bufio.NewScanner(res.Body)
	for scan.Scan() {
		if len(out) >= maxEvents || ctx.Err() != nil {
			return nil, unavailable
		}
		line := scan.Bytes()
		if json.Unmarshal(line, &row) != nil {
			return nil, unavailable
		}
		f, err := row.decode(source, extra != "", q.Dimension)
		if err != nil || f.at.Before(q.Range.From) || !f.at.Before(q.Range.To) {
			return nil, unavailable
		}
		if f.selected && extra != "" {
			f.raw = bytes.Clone(line)
		}
		// Avoid repeatedly copying a growing slice on large reads. Small
		// requests still pay only for the rows they actually return.
		if len(out) == 8192 {
			out = slices.Grow(out, maxEvents-len(out))
		}
		out = append(out, f)
	}
	if scan.Err() != nil {
		return nil, unavailable
	}
	return out, nil
}

type flow struct {
	id          string
	at          time.Time
	raw         []byte
	fields      object
	selected    bool
	src, dst    netip.Addr
	bytes, pkts value
	sampled     bool
}

// Positional columns in selectFlows and listColumns. The scratch slice is
// reused across rows. No reference to it survives decode.
type compactRow []any

const (
	observed = iota
	selected
	bytesDelta
	packetsDelta
	sampling
	family
	srcAddr
	dstAddr
	protocol
	dstPort
	ingressInterface
	egressInterface
	ingressVLAN
	egressVLAN
	aggregateWidth
)
const (
	received = aggregateWidth + iota
	observedFrom
	sessionID
	domain
	exported
	sequence
	setIndex
	recordIndex
	startNS
	endNS
	srcPort
	bytesTotal
	packetsTotal
	direction
	natEvidence
	legacyInterval
	legacyAlgorithm
	selectorAlgorithm
	packetInterval
	packetSpace
	unknownFields
	unsupportedFields
	fullWidth
)

func (row compactRow) instant(i int) (time.Time, error) {
	text, ok := row[i].(string)
	if !ok {
		return time.Time{}, unavailable
	}
	ns, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return time.Time{}, unavailable
	}
	return time.Unix(0, ns).UTC(), nil
}

func (row compactRow) counter(i int) (value, error) {
	if row[i] == nil {
		return value{}, nil
	}
	text, ok := row[i].(string)
	if !ok {
		return value{}, unavailable
	}
	n, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return value{}, unavailable
	}
	return value{known: true, n: n}, nil
}

func (row compactRow) address(i int) (netip.Addr, error) {
	if row[i] == nil {
		return netip.Addr{}, nil
	}
	text, _ := row[i].(string)
	a, err := netip.ParseAddr(text)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, unavailable
	}
	if row[family] == float64(4) {
		a = a.Unmap()
	}
	return a, nil
}

func (row compactRow) decode(source string, full bool, dimension string) (flow, error) {
	var f flow
	if full && len(row) != fullWidth || !full && len(row) != aggregateWidth {
		return f, unavailable
	}
	var err error
	if f.at, err = row.instant(observed); err != nil {
		return f, err
	}
	if row[selected] != float64(0) && row[selected] != float64(1) {
		return f, unavailable
	}
	f.selected = row[selected] == float64(1)
	if f.bytes, err = row.counter(bytesDelta); err != nil {
		return f, err
	}
	if f.pkts, err = row.counter(packetsDelta); err != nil {
		return f, err
	}
	if f.src, err = row.address(srcAddr); err != nil {
		return f, err
	}
	if f.dst, err = row.address(dstAddr); err != nil {
		return f, err
	}
	f.sampled = row[sampling] == "record" || row[sampling] == "options"
	if !full {
		// Only numeric dimensions need a lookup. Address rankings and entity
		// series use the parsed addresses directly.
		if f.selected {
			switch dimension {
			case "protocol":
				f.fields = object{"protocol": row[protocol]}
			case "dst_port":
				f.fields = object{"dst_port": row[dstPort]}
			case "interface":
				f.fields = object{"ingress_interface": row[ingressInterface], "egress_interface": row[egressInterface]}
			case "vlan":
				f.fields = object{"ingress_vlan": row[ingressVLAN], "egress_vlan": row[egressVLAN]}
			}
		}
		return f, nil
	}
	// Check the full projection even when a row will not be displayed.
	if _, err = row.instant(received); err != nil {
		return f, err
	}
	for _, i := range []int{startNS, endNS} {
		if row[i] != nil {
			if _, err = row.instant(i); err != nil {
				return f, err
			}
		}
	}
	for _, i := range []int{bytesTotal, packetsTotal} {
		if _, err = row.counter(i); err != nil {
			return f, err
		}
	}
	switch row[observedFrom] {
	case "start", "end", "export":
	default:
		return f, unavailable
	}
	for _, i := range []int{unknownFields, unsupportedFields} {
		names, ok := row[i].([]any)
		if !ok && row[i] != nil {
			return f, unavailable
		}
		for _, name := range names {
			if _, ok := name.(string); !ok {
				return f, unavailable
			}
		}
	}
	key := row[sessionID : recordIndex+1]
	for _, v := range key {
		if v == nil {
			return f, unavailable
		}
	}
	if f.selected {
		// Preserve the v1 identity and tie break byte for byte.
		data, _ := json.Marshal(key)
		sum := sha256.Sum256(append([]byte(source), data...))
		f.id = hex.EncodeToString(sum[:16])
	}
	return f, nil
}

// Expand only the displayed page. The same bytes were validated during
// the scan, then copied before the scanner advanced.
func (f flow) display(source string) object {
	var row compactRow
	if err := json.Unmarshal(f.raw, &row); err != nil {
		return nil
	}
	fields := object{}
	for i, name := range map[int]string{
		family: "family", protocol: "protocol", srcPort: "src_port", dstPort: "dst_port",
		ingressInterface: "ingress_interface", egressInterface: "egress_interface",
		ingressVLAN: "ingress_vlan", egressVLAN: "egress_vlan", direction: "direction",
		natEvidence: "nat_evidence", sampling: "sampling", bytesDelta: "bytes_delta",
		packetsDelta: "packets_delta", bytesTotal: "bytes_total", packetsTotal: "packets_total",
	} {
		if v := row[i]; v != nil && v != "absent" {
			fields[name] = v
		}
	}
	if f.src.IsValid() {
		fields["src_addr"] = f.src.String()
	}
	if f.dst.IsValid() {
		fields["dst_addr"] = f.dst.String()
	}
	for i, name := range map[int]string{startNS: "start_utc", endNS: "end_utc"} {
		if row[i] != nil {
			fields[name], _ = row.instant(i)
		}
	}
	if f.sampled {
		evidence := object{"source": row[sampling]}
		for i, name := range []string{"legacy_interval", "legacy_algorithm", "selector_algorithm", "packet_interval", "packet_space"} {
			if v := row[legacyInterval+i]; v != nil {
				evidence[name] = v
			}
		}
		fields["sampling"] = evidence
	}
	for i, state := range []string{"unknown", "unsupported"} {
		names, _ := row[unknownFields+i].([]any)
		for _, k := range names {
			fields[k.(string)] = state
		}
	}
	receipt, _ := row.instant(received)
	return object{"id": f.id, "observed_utc": utc(f.at), "observed_from": row[observedFrom], "received_utc": utc(receipt), "source_id": source, "flow": fields}
}
