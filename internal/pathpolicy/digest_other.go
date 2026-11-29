//go:build !linux

package pathpolicy

import (
	"context"
	"os"
)

func DigestFileAt(context.Context, *os.File, string) (string, int64, error) {
	return "", 0, unsupported()
}
func (*CapturedFile) RemoveIfDigest(context.Context, string, int64) (bool, error) {
	return false, unsupported()
}
