//go:build !linux

package worker

import "io"

func touchCache(string)     {}
func evictCaches(io.Writer) {}
