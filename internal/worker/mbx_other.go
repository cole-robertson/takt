//go:build !linux

package worker

import (
	"context"
	"io"
)

func mbxContainer(context.Context, string, map[string]string, io.Writer) []string { return nil }
func mbxHostPath(context.Context, string) string                                  { return "" }
