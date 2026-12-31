//go:build !unix

package main

import "errors"

func freeDiskBytes(_ string) (uint64, error) {
	return 0, errors.New("disk stat unavailable on this OS")
}
