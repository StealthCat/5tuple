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
	}}, nil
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
const selectFlows = `SELECT toUnixTimestamp64Nano(observed_at) AS observed_ns,
 toUnixTimestamp64Nano(received_at) AS received_ns, observed_from,
 session_id, observation_domain, toUnixTimestamp(export_at) AS exported,
 sequence, set_index, record_index,
 toUnixTimestamp64Nano(start_utc) AS start_ns, toUnixTimestamp64Nano(end_utc) AS end_ns,
 family, src_addr, dst_addr, src_port, dst_port, protocol, ingress_interface, egress_interface,
 ingress_vlan, egress_vlan, bytes_delta, packets_delta, bytes_total, packets_total,
 direction, nat_evidence, sampling, sampling_legacy_interval, sampling_legacy_algorithm,
 sampling_selector_algorithm, sampling_packet_interval, sampling_packet_space,
 unknown_fields, unsupported_fields, toUInt8(ifNull(%s, 0)) AS selected
 FROM flowwatch.live_flows
 WHERE exporter_id = {source:UUID}
 AND observed_at >= fromUnixTimestamp64Nano({start:Int64})
 AND observed_at < fromUnixTimestamp64Nano({end:Int64})
 LIMIT %d SETTINGS max_execution_time=10, max_result_bytes=67108864,
 result_overflow_mode='throw', output_format_json_quote_64bit_integers=1 FORMAT JSONEachRow`

func (c *ClickHouse) read(ctx context.Context, source string, q request) ([]flow, error) {
	if q.Entity.Value != "" {
		q.Filter.Address = []string{q.Entity.Value}
	}
	params := map[string]string{
		"source": source[:8] + "-" + source[8:12] + "-" + source[12:16] + "-" + source[16:20] + "-" + source[20:],
		"start":  strconv.FormatInt(q.Range.From.UnixNano(), 10), "end": strconv.FormatInt(q.Range.To.UnixNano(), 10),
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("query", fmt.Sprintf(selectFlows, q.Filter.predicate(params), maxEvents+1))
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
	res, err := c.client.Do(req)
	if err != nil {
		return nil, unavailable
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("X-ClickHouse-Exception-Code") != "" {
		return nil, unavailable
	}
	var out []flow
	scan := bufio.NewScanner(res.Body)
	for scan.Scan() {
		if len(out) >= maxEvents || ctx.Err() != nil {
			return nil, unavailable
		}
		f, err := decodeFlow(scan.Bytes(), source)
		if err != nil || f.at.Before(q.Range.From) || !f.at.Before(q.Range.To) {
			return nil, unavailable
		}
		out = append(out, f)
	}
	if scan.Err() != nil {
		return nil, unavailable
	}
	return out, nil
}

type flow struct {
	id           string
	at, received time.Time
	from         string
	fields       object
	selected     bool
	src, dst     netip.Addr
	bytes, pkts  value
	sampled      bool
}

func decodeFlow(line []byte, source string) (flow, error) {
	var row object
	var f flow
	if json.Unmarshal(line, &row) != nil {
		return f, unavailable
	}
	var key []any
	for _, k := range []string{"session_id", "observation_domain", "exported", "sequence", "set_index", "record_index"} {
		if row[k] == nil {
			return f, unavailable
		}
		key = append(key, row[k])
	}
	data, _ := json.Marshal(key)
	sum := sha256.Sum256(append([]byte(source), data...))
	f.id = hex.EncodeToString(sum[:16])
	f.fields = object{}
	for name, dst := range map[string]*time.Time{"observed_ns": &f.at, "received_ns": &f.received, "start_ns": nil, "end_ns": nil} {
		if row[name] == nil && dst == nil {
			continue
		}
		ns, err := strconv.ParseInt(fmt.Sprint(row[name]), 10, 64)
		if err != nil {
			return f, unavailable
		}
		t := time.Unix(0, ns).UTC()
		if dst != nil {
			*dst = t
		} else {
			f.fields[strings.TrimSuffix(name, "_ns")+"_utc"] = t
		}
	}
	f.from, _ = row["observed_from"].(string)
	if f.from != "end" && f.from != "start" && f.from != "export" {
		return f, unavailable
	}
	selected, ok := row["selected"].(float64)
	if !ok || (selected != 0 && selected != 1) {
		return f, unavailable
	}
	f.selected = selected == 1
	for _, name := range []string{"family", "protocol", "src_port", "dst_port", "ingress_interface", "egress_interface", "ingress_vlan", "egress_vlan", "direction", "nat_evidence", "sampling"} {
		if v := row[name]; v != nil && v != "absent" {
			f.fields[name] = v
		}
	}
	for name, dst := range map[string]*netip.Addr{"src_addr": &f.src, "dst_addr": &f.dst} {
		if row[name] == nil {
			continue
		}
		a, e := netip.ParseAddr(fmt.Sprint(row[name]))
		if e != nil || a.Zone() != "" {
			return f, unavailable
		}
		if row["family"] == float64(4) {
			a = a.Unmap()
		}
		*dst = a
		f.fields[name] = a.String()
	}
	for _, k := range []string{"bytes_delta", "packets_delta", "bytes_total", "packets_total"} {
		if row[k] == nil {
			continue
		}
		v, ok := row[k].(string)
		n, e := strconv.ParseUint(v, 10, 64)
		if !ok || e != nil {
			return f, unavailable
		}
		f.fields[k] = v
		if k == "bytes_delta" {
			f.bytes = value{true, n}
		}
		if k == "packets_delta" {
			f.pkts = value{true, n}
		}
	}
	if v := row["sampling"]; v == "record" || v == "options" {
		evidence := object{"source": v}
		for _, name := range []string{"legacy_interval", "legacy_algorithm", "selector_algorithm", "packet_interval", "packet_space"} {
			if n := row["sampling_"+name]; n != nil {
				evidence[name] = n
			}
		}
		f.fields["sampling"] = evidence
		f.sampled = true
	}
	for _, state := range []string{"unknown", "unsupported"} {
		names, _ := row[state+"_fields"].([]any)
		for _, name := range names {
			k, ok := name.(string)
			if !ok {
				return f, unavailable
			}
			f.fields[k] = state
		}
	}
	return f, nil
}
