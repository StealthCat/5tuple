package read

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

const maxRecord = 1024

// Match services/writer records.markers. The name alone records withdrawal.
// A fallback rename can leave an enabled record inside the marker itself.
var withdrawalMarker = regexp.MustCompile(`^withdrawn-[1-9][0-9]{12}$`)

func clearOfWithdrawals(ctx context.Context, dir string) bool {
	d, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer d.Close()
	// Bound memory and require a complete listing, even on the final check.
	for ctx.Err() == nil {
		names, err := d.Readdirnames(64)
		for _, name := range names {
			if withdrawalMarker.MatchString(name) {
				return false
			}
		}
		if err != nil {
			return err == io.EOF
		}
	}
	return false
}

// RecordRevision reads the local withdrawal record, independently of ClickHouse.
// Keep only the directory name. A cached descriptor would miss atomic replacements.
func RecordRevision(dir string) DetailRevision {
	return func(ctx context.Context) (uint64, error) {
		if !filepath.IsAbs(dir) || ctx.Err() != nil {
			return 0, unavailable
		}
		path := filepath.Join(dir, "detail.json")
		before, err := os.Lstat(path)
		if err != nil || !before.Mode().IsRegular() || before.Size() > maxRecord {
			return 0, unavailable
		}
		f, err := os.Open(path)
		if err != nil {
			return 0, unavailable
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !os.SameFile(before, info) {
			return 0, unavailable
		}
		data, err := io.ReadAll(io.LimitReader(f, maxRecord+1))
		if err != nil || int64(len(data)) != before.Size() {
			return 0, unavailable
		}
		rev, err := grantRevision(data)
		if err != nil || !clearOfWithdrawals(ctx, dir) {
			return 0, unavailable
		}
		after, err := os.Lstat(path)
		if err != nil || !os.SameFile(info, after) || ctx.Err() != nil {
			return 0, unavailable
		}
		return rev, nil
	}
}

// Match the writer's v1 wire order and exact types. Comparing the whole
// canonical line rejects duplicated, missing, case-folded or unknown keys
// as well as trailing data. Never round-trip revisions through float64.
type detailRecord struct {
	Version     int    `json:"version"`
	State       string `json:"state"`
	Revision    uint64 `json:"revision"`
	SinceMilli  int64  `json:"enabled_since_ms"`
	WithdrawnAt int64  `json:"withdrawn_at_ms"`
	Token       string `json:"token"`
}

func grantRevision(data []byte) (uint64, error) {
	var r detailRecord
	if len(data) > maxRecord || json.Unmarshal(data, &r) != nil || r.Version != 1 || r.State != "enabled" ||
		r.Revision == 0 || r.SinceMilli <= 0 || r.WithdrawnAt != 0 || r.Token == "" {
		return 0, unavailable
	}
	line, err := json.Marshal(r)
	if err != nil || !bytes.Equal(data, append(line, '\n')) {
		return 0, unavailable
	}
	return r.Revision, nil
}
