package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// client speaks ClickHouse's HTTP interface.
type client struct {
	url, user, password string
	http                *http.Client
}

// dbError never carries the server's message, which can quote rows and filters.
type dbError struct {
	status int
	code   string // ClickHouse exception code
}

func (e *dbError) Error() string {
	return fmt.Sprintf("ClickHouse refused the request (HTTP %d, code %s)", e.status, e.code)
}

// errNotSent means that no connection was made, so nothing can have been stored.
var errNotSent = errors.New("cannot reach ClickHouse")

// surelyNotStored reports whether a failed INSERT of rows from that many observation
// hours left nothing behind. When in doubt it says no.
func surelyNotStored(err error, hours int) bool {
	if errors.Is(err, errNotSent) {
		return true
	}
	var e *dbError
	if !errors.As(err, &e) {
		return false
	}
	switch e.code {
	case "60", "81", "192", "202", "497", "516":
		// Unknown table, database or user, too many queries, no access: never started.
		return true
	case "26", "27", "117", "241", "243", "252":
		// Bad input, memory, disk space, too many parts. ClickHouse writes one part per
		// hour, so with several hours some may be stored already.
		return hours == 1
	}
	return false
}

// retryable reports whether the same request may succeed later. Anything but a
// refusal by the server, such as a lost connection, may.
func retryable(err error) bool {
	var e *dbError
	if !errors.As(err, &e) {
		return true
	}
	switch e.code {
	case "159", "164", "202", "209", "210", "241", "242", "243", "252", "319", "425", "439", "999":
		// Timeouts, read-only, busy, network, memory, disk space, too many parts.
		return true
	}
	return e.status == http.StatusBadGateway || e.status == http.StatusServiceUnavailable || e.status == http.StatusTooManyRequests
}

func newClient(rawURL, user, password string) (*client, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.User != nil {
		return nil, errors.New("FLOWWATCH_CLICKHOUSE_URL must be a URL without credentials")
	}
	ip := net.ParseIP(u.Hostname())
	local := u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return nil, errors.New("FLOWWATCH_CLICKHOUSE_URL must use https unless the host is loopback")
	}
	if user == "" {
		return nil, errors.New("FLOWWATCH_CLICKHOUSE_USER is required")
	}
	// One connection per request. ClickHouse closes idle ones after a time of its own choosing.
	// A request sent at that moment gets no reply, and nobody can tell whether it was carried out.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	return &client{url: strings.TrimSuffix(u.String(), "/") + "/", user: user, password: password, http: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func clientFromEnv() (*client, error) {
	var password string
	if path := os.Getenv("FLOWWATCH_CLICKHOUSE_PASSWORD_FILE"); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, errors.New("cannot read FLOWWATCH_CLICKHOUSE_PASSWORD_FILE")
		}
		password = strings.TrimSpace(string(b))
	}
	return newClient(os.Getenv("FLOWWATCH_CLICKHOUSE_URL"), os.Getenv("FLOWWATCH_CLICKHOUSE_USER"), password)
}

type params map[string]any

// do runs one statement. Values travel as parameters, never inside the SQL.
func (c *client) do(ctx context.Context, sql string, p params, body []byte) ([]byte, error) {
	out, _, err := c.send(ctx, sql, p, body)
	return out, err
}

// insert runs an INSERT ... SELECT and returns the number of rows written.
func (c *client) insert(ctx context.Context, sql string, p params) (uint64, error) {
	_, header, err := c.send(ctx, sql, p, nil)
	if err != nil {
		return 0, err
	}
	var summary struct {
		Written uint64 `json:"written_rows,string"`
	}
	if json.Unmarshal([]byte(header.Get("X-ClickHouse-Summary")), &summary) != nil {
		return 0, errors.New("unexpected reply from ClickHouse")
	}
	return summary.Written, nil
}

func (c *client) send(ctx context.Context, sql string, p params, body []byte) ([]byte, http.Header, error) {
	v := url.Values{"wait_end_of_query": {"1"}}
	for name, value := range p {
		v.Set("param_"+name, fmt.Sprint(value))
	}
	payload := []byte(sql)
	if body != nil {
		v.Set("query", sql)
		payload = body
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"?"+v.Encode(), bytes.NewReader(payload))
	if err != nil {
		return nil, nil, errors.New("cannot build request")
	}
	req.Header.Set("X-ClickHouse-User", c.user)
	req.Header.Set("X-ClickHouse-Key", c.password)
	res, err := c.http.Do(req)
	if op := (*net.OpError)(nil); errors.As(err, &op) && op.Op == "dial" {
		return nil, nil, errNotSent
	} else if err != nil {
		return nil, nil, errors.New("no reply from ClickHouse")
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, nil, errors.New("connection to ClickHouse was lost")
	}
	if code := res.Header.Get("X-ClickHouse-Exception-Code"); res.StatusCode != http.StatusOK || code != "" {
		return nil, nil, &dbError{res.StatusCode, code}
	}
	return out, res.Header, nil
}

func (c *client) exec(ctx context.Context, sql string, p params) error {
	_, err := c.do(ctx, sql, p, nil)
	return err
}

// query decodes one T per row.
func query[T any](ctx context.Context, c *client, sql string, p params) ([]T, error) {
	out, err := c.do(ctx, sql+"\nFORMAT JSONEachRow SETTINGS output_format_json_quote_64bit_integers = 0", p, nil)
	if err != nil {
		return nil, err
	}
	var rows []T
	d := json.NewDecoder(bytes.NewReader(out))
	for {
		var row T
		if err := d.Decode(&row); err == io.EOF {
			return rows, nil
		} else if err != nil {
			return nil, errors.New("unexpected reply from ClickHouse")
		}
		rows = append(rows, row)
	}
}

func dateTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }
func millis(t time.Time) string   { return t.UTC().Format("2006-01-02 15:04:05.000") }
