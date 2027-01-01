//go:build !linux

package main

import (
	"errors"
	"net"
)

type socket struct{ listener *net.UnixListener }

func openSocket(string) (*socket, error) { return nil, errors.New("-socket needs Linux") }
func (*socket) remove()                  {}
func (*socket) close()                   {}
func peerClosed(*net.UnixConn) bool      { return false }
