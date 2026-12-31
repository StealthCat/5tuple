// Package notifications delivers redacted activations for one rule to an
// explicitly approved HTTPS endpoint. There is no automatic startup or queue.
package notifications

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/StealthCat/FlowWatch/services/alerts"
)

// Policy is trusted administrator configuration for one source and rule instance.
type Policy struct {
	Enabled, Admin, Notify bool
	EnabledAt              time.Time
	Destination            string                `json:"-"`
	Allowlist              map[string]netip.Addr `json:"-"`
	Category               alerts.Kind
	Cooldown               time.Duration
}

// Authorization and the source retention deadline must be refreshed on each call.
type Access struct {
	Admin, Notify, Permitted bool
	Expires                  time.Time
}

type State string

const (
	Off        State = "disabled"
	Ready      State = "ready"
	Suppressed State = "suppressed"
	Waiting    State = "retry"
	Delivered  State = "delivered"
	Failed     State = "failed"
	Expired    State = "expired"
)

type Status struct {
	State    State
	Attempts int
	Next     time.Time
}

// One serialized owner per rule. Keep only the high-water mark, opaque ID
// and scheduling metadata. The caller supplies fresh evidence on every try.
type Dispatcher struct {
	hook                                   *webhook
	category                               alerts.Kind
	enabledAt, cooldownUntil, deadline, at time.Time
	cooldown                               time.Duration
	serial, incident                       uint64
	id                                     string
	status                                 Status
}

func valid(k alerts.Kind) bool {
	return k == alerts.Stall || k == alerts.Decode || k == alerts.Volume
}

// New performs no I/O. Supply trusted server-side policy and a secret reader.
func New(p Policy, read Credential) (*Dispatcher, error) {
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	return newDispatcher(p, read, dialer.DialContext)
}

func newDispatcher(p Policy, read Credential, dial dialFunc) (*Dispatcher, error) {
	if !p.Enabled {
		return &Dispatcher{}, nil
	}
	host, ip, ok := approved(p)
	if !p.Admin || !p.Notify || p.EnabledAt.IsZero() || !valid(p.Category) ||
		p.Cooldown <= 0 || read == nil || !ok {
		return nil, errors.New("notification policy denied")
	}
	return &Dispatcher{hook: newWebhook(host, ip, p.Destination, read, dial), category: p.Category,
		enabledAt: p.EnabledAt, cooldown: p.Cooldown, status: Status{State: Ready}}, nil
}

// Disable permanently retires this instance and clears retry state.
func (d *Dispatcher) Disable() { *d = Dispatcher{} }

func (d *Dispatcher) Status() Status {
	if d.hook == nil {
		return Status{State: Off}
	}
	return d.status
}

func (d *Dispatcher) finish(state State) Status {
	d.id = ""
	d.status.State = state
	d.status.Next = time.Time{}
	return d.status
}

type payload struct {
	ID       string      `json:"event_id"`
	Time     time.Time   `json:"time"`
	Severity string      `json:"severity"`
	Category alerts.Kind `json:"category"`
}

func encode(t alerts.Transition, id string) ([]byte, error) {
	if !valid(t.Policy.Kind) || !t.Policy.Enabled || t.To != alerts.Active ||
		t.At.IsZero() || t.Serial == 0 || t.Incident == 0 {
		return nil, errors.New("invalid activation")
	}
	return json.Marshal(payload{id, t.At.UTC(), "warning", t.Policy.Kind})
}

// Preview renders the exact field set without reading configuration or sending.
func Preview(t alerts.Transition) ([]byte, error) { return encode(t, "preview") }

// Try makes at most one synchronous attempt. Supply the original activation and
// the latest evaluator snapshot, even while waiting for a retry. Older serials
// and completed events return the latest status without scheduling more work.
func (d *Dispatcher) Try(ctx context.Context, now time.Time, t alerts.Transition, current alerts.Evaluator, access Access) Status {
	if d.hook == nil {
		return d.Status()
	}
	if !access.Admin || !access.Notify || !access.Permitted {
		d.Disable()
		return d.Status()
	}
	if t.Serial < d.serial || (t.Serial == d.serial && d.status.State != Waiting) {
		return d.Status()
	}
	fresh := t.Serial > d.serial
	if fresh {
		d.serial, d.incident, d.at = t.Serial, t.Incident, t.At
		d.status = Status{}
		d.deadline = t.At.Add(time.Hour)
	}
	if access.Expires.Before(d.deadline) {
		d.deadline = access.Expires
	}
	if access.Expires.IsZero() || !now.Before(d.deadline) {
		return d.finish(Expired)
	}
	if t.Policy.Kind != d.category || !t.At.Equal(d.at) || t.Incident != d.incident ||
		t.At.Before(d.enabledAt) || now.Before(t.At) || current.At.After(now) || current.At.Before(t.At) ||
		current.Serial != t.Serial || current.Incident != t.Incident || current.Policy != t.Policy ||
		current.Quiet || current.Phase != alerts.Active || ctx.Err() != nil {
		return d.finish(Suppressed)
	}
	if fresh {
		if t.At.Before(d.cooldownUntil) {
			return d.finish(Suppressed)
		}
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return d.finish(Failed)
		}
		d.id = hex.EncodeToString(id[:])
	}
	body, err := encode(t, d.id)
	if err != nil {
		return d.finish(Suppressed)
	}
	if now.Before(d.status.Next) {
		return d.Status()
	}
	ctx, cancel := context.WithTimeout(ctx, min(3*time.Second, d.deadline.Sub(now)))
	defer cancel()
	token, err := d.hook.credential(ctx)
	if err != nil || ctx.Err() != nil || len(token) > 4096 || !bearer.MatchString(token) {
		return d.finish(Suppressed)
	}
	if fresh {
		d.cooldownUntil = now.Add(d.cooldown)
	}
	d.status.Attempts++
	code := d.hook.post(ctx, body, token)
	if code >= 200 && code < 300 {
		return d.finish(Delivered)
	}
	transient := code == 0 || code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || (code >= 500 && code < 600)
	if !transient || d.status.Attempts >= 3 || ctx.Err() != nil {
		return d.finish(Failed)
	}
	next := now.Add(time.Second << (d.status.Attempts - 1))
	if !next.Before(d.deadline) {
		return d.finish(Expired)
	}
	d.status.Next, d.status.State = next, Waiting
	return d.Status()
}
