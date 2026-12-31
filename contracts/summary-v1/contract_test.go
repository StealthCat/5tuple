package main

import "testing"

// Keep schema and documentation checks available on hosts without a UDP
// listener or POSIX signals. The Linux integration job also runs go run .
func TestContract(t *testing.T) {
	s, err := compile()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("cases", func(t *testing.T) {
		if err := checkCases(s); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("example", func(t *testing.T) {
		if err := checkExample(s); err != nil {
			t.Fatal(err)
		}
	})
}
