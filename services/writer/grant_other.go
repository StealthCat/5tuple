//go:build !linux

package main

import (
	"context"
	"errors"
	"os"
	"time"
)

var errOnlyLinux = errors.New("the live grant needs Linux")

func bootTime() time.Duration { return -1 }

func (d records) sound(bool) error { return errOnlyLinux }

func serveGrants(context.Context, records, records, string, material) error { return errOnlyLinux }

func (c command) drain(context.Context, string) (*os.File, error) { return nil, errOnlyLinux }

func (c command) alone(context.Context) (*os.File, error) { return nil, errOnlyLinux }

func (d records) single() func() error { return func() error { return errOnlyLinux } }
