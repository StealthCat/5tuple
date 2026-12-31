// Command summary-v1 checks FlowWatch summary v1 output against schema.json.
//
//	go run .            check the cases, the documented example and a live collector
//	go run . FILE       check every line of a file (- reads standard input)
package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type testCase struct {
	Name     string `json:"name"`
	Valid    bool   `json:"valid"`
	Reason   string `json:"reason"`
	At       string `json:"at"`
	Keyword  string `json:"keyword"`
	Exceeds  bool   `json:"exceeds_safe_integer"`
	JSONLine string `json:"line"`
}

var counts = []string{"datagrams", "rejected", "invalid", "missing_template", "templates", "options",
	"records", "ipv4", "ipv6", "vlan", "interfaces", "sampling", "octets"}

func compile() (*jsonschema.Schema, error) {
	c := jsonschema.NewCompiler()
	c.AssertFormat() // without this, "format" is only a note and impossible dates pass
	return c.Compile("schema.json")
}

// problems maps "location keyword" to a message, and is empty for a valid line.
func problems(s *jsonschema.Schema, line string) (map[string]string, map[string]any) {
	// This decoder keeps numbers as text, so large counters are compared exactly.
	v, err := jsonschema.UnmarshalJSON(strings.NewReader(line))
	if err != nil {
		return map[string]string{" json": err.Error()}, nil
	}
	found := map[string]string{}
	var ve *jsonschema.ValidationError
	if err := s.Validate(v); errors.As(err, &ve) {
		var walk func(*jsonschema.ValidationError)
		walk = func(e *jsonschema.ValidationError) {
			for _, c := range e.Causes {
				walk(c)
			}
			if len(e.Causes) == 0 {
				at := ""
				if len(e.InstanceLocation) > 0 {
					at = "/" + strings.Join(e.InstanceLocation, "/")
				}
				path := e.ErrorKind.KeywordPath()
				found[at+" "+path[len(path)-1]] = e.Error()
			}
		}
		walk(ve)
	} else if err != nil {
		found[" schema"] = err.Error()
	}
	row, _ := v.(map[string]any)
	return found, row
}

func count(row map[string]any, key string) *big.Int {
	r, ok := new(big.Rat).SetString(fmt.Sprint(row[key]))
	if !ok || !r.IsInt() {
		return new(big.Int)
	}
	return new(big.Int).Set(r.Num())
}

// inconsistencies covers relationships that JSON Schema cannot express.
func inconsistencies(row map[string]any) (out []string) {
	limit := func(key string, max *big.Int, of string) {
		if count(row, key).Cmp(max) > 0 {
			out = append(out, key+" exceeds "+of)
		}
	}
	for _, k := range []string{"ipv4", "ipv6", "vlan", "interfaces"} {
		limit(k, count(row, "records"), "records")
	}
	limit("sampling", new(big.Int).Add(count(row, "records"), count(row, "options")), "records + options")
	own := new(big.Int).Sub(count(row, "datagrams"), count(row, "rejected"))
	limit("invalid", own, "datagrams - rejected")
	limit("missing_template", own, "datagrams - rejected")
	return out
}

func checkLine(s *jsonschema.Schema, line string) (map[string]any, error) {
	p, row := problems(s, line)
	if len(p) > 0 {
		return nil, errors.New(strings.Join(slices.Sorted(maps.Values(p)), "; "))
	}
	if odd := inconsistencies(row); len(odd) > 0 {
		return nil, errors.New(strings.Join(odd, "; "))
	}
	return row, nil
}

func checkCases(s *jsonschema.Schema) error {
	b, err := os.ReadFile("cases.json")
	if err != nil {
		return err
	}
	var cases []testCase
	if err := json.Unmarshal(b, &cases); err != nil {
		return err
	}
	safe := big.NewInt(1<<53 - 1)
	var bad []error
	for _, c := range cases {
		p, row := problems(s, c.JSONLine)
		if c.Valid {
			exceeds := slices.ContainsFunc(counts, func(k string) bool { return count(row, k).Cmp(safe) > 0 })
			if _, err := checkLine(s, c.JSONLine); err != nil {
				bad = append(bad, fmt.Errorf("%s: want valid, got %w", c.Name, err))
			} else if exceeds != c.Exceeds {
				bad = append(bad, fmt.Errorf("%s: exceeds_safe_integer should be %v", c.Name, exceeds))
			}
		} else if _, ok := p[c.At+" "+c.Keyword]; !ok || c.Reason == "" {
			bad = append(bad, fmt.Errorf("%s: want %q at %q, got %v", c.Name, c.Keyword, c.At, p))
		}
	}
	if len(cases) == 0 {
		return errors.New("no cases found")
	}
	fmt.Printf("%d of %d cases behave as expected\n", len(cases)-len(bad), len(cases))
	return errors.Join(bad...)
}

func checkExample(s *jsonschema.Schema) error {
	b, err := os.ReadFile("../../docs/summary-v1.md")
	if err != nil {
		return err
	}
	_, rest, ok := strings.Cut(strings.ReplaceAll(string(b), "\r\n", "\n"), "```json\n")
	line, _, closed := strings.Cut(rest, "\n```")
	if !ok || !closed {
		return errors.New("no JSON example in docs/summary-v1.md")
	}
	if _, err := checkLine(s, line); err != nil {
		return fmt.Errorf("documented example: %w", err)
	}
	fmt.Println("documented example is valid")
	return nil
}

func checkStream(s *jsonschema.Schema, r io.Reader) error {
	in := bufio.NewScanner(r)
	in.Buffer(nil, 1<<20)
	var bad []error
	n, rows := 0, 0
	for in.Scan() {
		n++
		if strings.TrimSpace(in.Text()) == "" {
			continue
		}
		rows++
		if _, err := checkLine(s, in.Text()); err != nil {
			bad = append(bad, fmt.Errorf("line %d: %w", n, err))
		}
	}
	if err := in.Err(); err != nil {
		return err
	}
	if rows == 0 {
		return errors.New("no rows found")
	}
	fmt.Printf("%d of %d rows are valid\n", rows-len(bad), rows)
	return errors.Join(bad...)
}

func words(v ...uint16) (b []byte) {
	for _, x := range v {
		b = binary.BigEndian.AppendUint16(b, x)
	}
	return b
}

func message(set uint16, body []byte) []byte {
	return append(words(10, uint16(20+len(body)), 0, 0, 0, 0, 0, 1, set, uint16(4+len(body))), body...)
}

// checkCollector builds the collector and compares real output with known synthetic packets.
func checkCollector(s *jsonschema.Schema) (err error) {
	dir, err := os.MkdirTemp("", "flowwatch-contract-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	bin := filepath.Join(dir, "collector")
	build := exec.Command("go", "build", "-o", bin, "./collector")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("build collector: %w\n%s", err, out)
	}

	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "FLOWWATCH_BIND=127.0.0.1", "FLOWWATCH_EXPORTER=127.0.0.1", "FLOWWATCH_INTERVAL=1s")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	guard := time.AfterFunc(15*time.Second, func() { cmd.Process.Kill() })
	defer guard.Stop()
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
		if msg := strings.TrimSpace(stderr.String()); err != nil && msg != "" {
			err = fmt.Errorf("%w (collector said: %s)", err, msg)
		}
	}()

	in := bufio.NewScanner(out)
	next := func(name string, want map[string]string) error {
		if !in.Scan() {
			return fmt.Errorf("%s: collector stopped without a row", name)
		}
		row, err := checkLine(s, in.Text())
		if err != nil {
			return fmt.Errorf("%s: %w: %s", name, err, in.Text())
		}
		for _, k := range counts {
			w := want[k]
			if w == "" {
				w = "0"
			}
			if got := fmt.Sprint(row[k]); got != w {
				return fmt.Errorf("%s: %s is %s, want %s", name, k, got, w)
			}
		}
		return nil
	}

	if err := next("first idle window", nil); err != nil {
		return err
	}
	// A row has just been written, so everything below lands in the next window.
	conn, err := net.Dial("udp4", "127.0.0.1:2055")
	if err != nil {
		return err
	}
	defer conn.Close()
	flow4 := message(256, words(0xc000, 0x0201, 7, 3, 0x0020, 0, 0, 1)) // 192.0.2.1, 2^53+1 octets
	for _, p := range [][]byte{
		flow4, // before its template: missing
		message(2, words(256, 4, 8, 4, 58, 2, 10, 2, 1, 8)),
		message(2, words(257, 1, 27, 16)),
		message(3, words(258, 2, 1, 149, 4, 34, 4)),
		flow4,
		message(257, words(0x2001, 0x0db8, 0, 0, 0, 0, 0, 1)),
		message(258, words(0, 1, 0, 100)),
		[]byte("not ipfix"),
	} {
		if _, err := conn.Write(p); err != nil {
			return err
		}
	}
	if err := next("active window", map[string]string{"datagrams": "8", "invalid": "1", "missing_template": "1",
		"templates": "3", "options": "1", "records": "2", "ipv4": "1", "ipv6": "1", "vlan": "1", "interfaces": "1",
		"sampling": "1", "octets": "9007199254740993"}); err != nil {
		return err
	}
	if err := next("later idle window", nil); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	if err := next("final short window", nil); err != nil {
		return err
	}
	if in.Scan() {
		return fmt.Errorf("unexpected output after the final window: %s", in.Text())
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("collector exit: %w", err)
	}
	fmt.Println("collector output is valid: idle, active, idle and final windows")
	return nil
}

func run() error {
	s, err := compile()
	if err != nil {
		return err
	}
	if len(os.Args) > 2 {
		return errors.New("usage: go run . [FILE|-]")
	}
	if len(os.Args) == 2 {
		if os.Args[1] == "-" {
			return checkStream(s, os.Stdin)
		}
		f, err := os.Open(os.Args[1])
		if err != nil {
			return err
		}
		defer f.Close()
		return checkStream(s, f)
	}
	return errors.Join(checkCases(s), checkExample(s), checkCollector(s))
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
