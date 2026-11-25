//go:build !dev

package main

import (
	"errors"
	"io"
)

// dataKey has no source in a release build until the TPM is supported, so
// the development key file never reaches one.
func dataKey(func(string) string, io.Writer) ([]byte, error) {
	return nil, errors.New("this build cannot read secrets: release builds keep the data key in the TPM, which is not supported yet")
}
