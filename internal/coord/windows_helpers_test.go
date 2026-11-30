package coord

import (
	"os"
	"strconv"
)

func mkdirAll(p string) error           { return os.MkdirAll(p, 0o755) }
func writeFile(p, content string) error { return os.WriteFile(p, []byte(content), 0o644) }
func itoa(n int64) string               { return strconv.FormatInt(n, 10) }
