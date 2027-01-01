package auth

import "testing"

func TestPrivateRevocation(t *testing.T) {
	l := newLab(t, ReadDetail)
	admin, _ := l.withAccounts()
	id := l.id("vera")
	path := "/api/accounts/" + id
	calls := 0
	l.service.revokePrivate = func(got string) {
		if got != id {
			t.Fatal("wrong owner")
		}
		calls++
	}
	admin.want(409, "PATCH", "/api/accounts/"+l.id("root"), `{"disabled":true}`)
	admin.want(409, "DELETE", "/api/accounts/"+l.id("root"), "")
	admin.want(200, "PATCH", path, `{"role":"viewer","disabled":false}`)
	if calls != 0 {
		t.Fatal("rejected or unchanged update revoked data")
	}
	for _, step := range []struct {
		body string
		want int
	}{
		{`{"role":"admin"}`, 1},
		{`{"role":"viewer"}`, 2},
		{`{"disabled":true}`, 3},
		{`{"disabled":true}`, 3},
		{`{"disabled":false}`, 3},
	} {
		admin.want(200, "PATCH", path, step.body)
		if calls != step.want {
			t.Fatalf("got %d callbacks, want %d", calls, step.want)
		}
	}
	admin.want(400, "PATCH", path, `{"password":"short"}`)
	if calls != 3 {
		t.Fatal("failed reset revoked data")
	}
	admin.want(200, "PATCH", path, `{"password":"TEST-ONLY-replacement-password"}`)
	if calls != 4 {
		t.Fatal("missing reset callback")
	}
	admin.want(204, "DELETE", path, "")
	if calls != 5 {
		t.Fatal("missing deletion callback")
	}
}
