//go:build !linux

package main

import "errors"

func lockRecord(string) (func(), error) {
	return nil, errors.New("the detail record can only be changed on Linux")
}
