package container

import (
	"encoding/json"
	"testing"

	"takt.now/takt/internal/model"
)

func TestSidecarMemoryCountsDeclaredLimitsAndDefaults(t *testing.T) {
	var cfg struct {
		Services map[string]ComposeService `json:"services"`
	}
	raw := `{"services":{
		"app":{"depends_on":{"postgres":{},"redis":{}}},
		"postgres":{"deploy":{"resources":{"limits":{"memory":"2147483648"}}}},
		"redis":{"mem_limit":"512m"},
		"unused":{}
	}}`
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	c := &model.Container{Service: "app"}
	if total, all := SidecarMemory(cfg.Services, c); total != 2048+512 || !all {
		t.Fatalf("got %d %v", total, all)
	}
	c.RunServices = []string{"postgres", "unused"}
	if total, all := SidecarMemory(cfg.Services, c); total != 2048+DefaultSidecarMemMB || all {
		t.Fatalf("got %d %v", total, all)
	}
}

func TestParseMemMB(t *testing.T) {
	for in, want := range map[string]int{`"1073741824"`: 1024, `1073741824`: 1024, `"2g"`: 2048, `"512MB"`: 512, `"0"`: 0, `null`: 0, `"x"`: 0} {
		if got := parseMemMB(json.RawMessage(in)); got != want {
			t.Errorf("parseMemMB(%s) = %d, want %d", in, got, want)
		}
	}
}
