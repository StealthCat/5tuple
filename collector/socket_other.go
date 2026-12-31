//go:build !linux

package main

import (
	"errors"
	"net"
)

const socketsSupported = false

func dialSink(string) (net.Conn, error) { return nil, errors.New("unsupported") }
