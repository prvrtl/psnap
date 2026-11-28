//go:build !unix

package config

import "errors"

var ErrLocked = errors.New("another sync is already running")

func Lock() (func(), error) { return func() {}, nil }
