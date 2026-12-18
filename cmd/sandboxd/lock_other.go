//go:build !linux

package main

import (
	"errors"
	"os"
)

func reserveSocket(string) (*os.File, error) {
	return nil, errors.New("sandboxd requires Linux with rootless Docker")
}
