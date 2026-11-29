//go:build !linux

package worker

import "io"

func touchCache(string)      {}
func evictScratch(io.Writer) {}
