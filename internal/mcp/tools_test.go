package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"takt.now/takt/internal/paths"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"takt.now/takt/internal/coord"
	"takt.now/takt/internal/model"
)

// The coordinator these tests start keeps its registry and its machine's
// settings in Takt's cache directory: keep them out of the real one, and
// never let a setting start a real Windows image build here.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "takt-mcp-cache-")
	if err != nil {
		panic(err)
	}
	os.Setenv("TAKT_CACHE_DIR", dir)
	paths.IgnoreSystemInstall() // never the machine's real system install (/etc/takt/system.json)
	os.Setenv("TAKT_WINDOWS_VMS", "off")
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// agentSession is an MCP client session, named test-agent, talking to the
// Takt MCP server, which talks to a coordinator with a small fleet: kvmbox
// (Linux, KVM, Windows VMs off), gpubox (an NVIDIA card) and laptop (nobody
// uses it for jobs). The coordinator's own machine is the one running the
// test, whatever it has, so the checks name machines.
func agentSession(t *testing.T) (*mcp.ClientSession, *coord.Coordinator) {
	t.Helper()
	return agentSessionWith(t, nil)
}

// agentSessionWith is agentSession with the MCP client's options.
func agentSessionWith(t *testing.T, opts *mcp.ClientOptions) (*mcp.ClientSession, *coord.Coordinator) {
	t.Helper()
	stateDir, err := os.MkdirTemp("", "takt-mcp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(stateDir) })
	c, err := coord.New(coord.Config{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	off := false
	for _, m := range []model.Machine{
		{Name: "kvmbox", OS: "linux", Arch: "amd64", Online: true, Cores: 24, MemTotalMB: 61440, WindowsVMs: &off,
			Docker: &model.DockerEngine{}, Features: []string{"linux", "amd64", "kvm", "docker"}},
		{Name: "gpubox", OS: "linux", Arch: "amd64", Online: true, Cores: 12, MemTotalMB: 32768, Docker: &model.DockerEngine{GPU: true},
			GPUs: []model.GPU{{Vendor: "nvidia", Caps: []string{"cuda"}, MemMB: 24576}}, Features: []string{"linux", "amd64", "docker", "cuda"}},
		{Name: "laptop", OS: "linux", Arch: "amd64", Online: true, PausedSince: time.Now(), Cores: 16, MemTotalMB: 32768,
			Docker: &model.DockerEngine{}, Features: []string{"linux", "amd64", "docker", "browser"}},
	} {
		if err := c.AddMachine(m); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = c.ServeUnix(ctx) }()
	time.Sleep(100 * time.Millisecond)

	ct, st := mcp.NewInMemoryTransports()
	if _, err := newServer(coord.NewClient(stateDir), nil).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "1"}, opts).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, c
}

func callText(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError
}

func TestCapabilitiesTool(t *testing.T) {
	cs, _ := agentSession(t)
	text, isErr := callText(t, cs, "capabilities", nil)
	if isErr {
		t.Fatal(text)
	}
	var fc coord.FleetCapabilities
	if err := json.Unmarshal([]byte(text), &fc); err != nil {
		t.Fatal(err)
	}
	by := map[string]coord.FleetCapability{}
	for _, c := range fc.Capabilities {
		by[c.Name] = c
	}
	if c := by["cuda"]; !availableOn(c, "gpubox") || availableOn(c, "kvmbox") {
		t.Errorf("cuda: %+v", c)
	}
	if r := routeOn(by["windows"], "kvmbox"); r == nil || r.Setting != "windows" || r.Command != "takt machine set kvmbox --windows on" {
		t.Errorf("windows: %+v", by["windows"])
	}
	if r := routeOn(by["browser"], "laptop"); r == nil || !r.AskUser || r.Reason != "not used for jobs" {
		t.Errorf("browser: %+v", by["browser"])
	}
	if routeOn(by["windows"], "gpubox") != nil || availableOn(by["windows"], "gpubox") {
		t.Errorf("gpubox has no KVM: %+v", by["windows"])
	}

	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "capabilities" && !strings.Contains(tool.Description, "before submitting") {
			t.Errorf("capabilities says to check it first: %s", tool.Description)
		}
		if tool.Name == "machine_setting" && !strings.Contains(tool.Description, "only when the user asked") {
			t.Errorf("machine_setting says when to turn one off: %s", tool.Description)
		}
	}
}

func TestMachineSettingTool(t *testing.T) {
	t.Setenv("TAKT_SESSION", "")
	cs, c := agentSession(t)
	log := stderrOf(t, func() {
		text, isErr := callText(t, cs, "machine_setting", map[string]any{"machine": "kvmbox", "setting": "windows", "on": true})
		if isErr || !strings.HasPrefix(text, "windows on for kvmbox") {
			t.Errorf("turned on: %q %v", text, isErr)
		}
	})
	wd, _ := os.Getwd()
	want := "takt: Windows VMs on for kvmbox, from MCP (test-agent in " + filepathBase(wd) + ")"
	if !strings.Contains(log, want) {
		t.Errorf("log %q lacks %q", log, want)
	}
	caps, err := c.Capabilities()
	if err != nil {
		t.Fatal(err)
	}
	for _, fc := range caps.Capabilities {
		if r := routeOn(fc, "kvmbox"); fc.Name == "windows" && (r == nil || !r.Soon || r.Setting != "") {
			t.Errorf("kvmbox gets its image ready now: %+v", fc)
		}
	}

	// Using a machine for jobs, Interactive and auto-sleep are the person's.
	for _, setting := range []string{"jobs", "paused", "interactive", "auto_sleep"} {
		text, isErr := callText(t, cs, "machine_setting", map[string]any{"machine": "laptop", "setting": setting, "on": true})
		if !isErr || !strings.Contains(text, "the person's") {
			t.Errorf("%s: %q %v", setting, text, isErr)
		}
	}
	// A machine that can't have it says why.
	if text, isErr := callText(t, cs, "machine_setting", map[string]any{"machine": "gpubox", "setting": "windows", "on": true}); !isErr || !strings.Contains(text, "KVM") {
		t.Errorf("gpubox: %q %v", text, isErr)
	}
}

func TestSubmitRefusesWhatNoMachineCanRun(t *testing.T) {
	cs, _ := agentSession(t)
	text, isErr := callText(t, cs, "run", map[string]any{"command": "true", "features": []string{"sparc"}})
	if !isErr || !strings.Contains(text, "no machine can run a job that needs sparc: no machine has sparc") {
		t.Errorf("sparc: %q %v", text, isErr)
	}
}

func availableOn(c coord.FleetCapability, machine string) bool {
	for _, m := range c.Available {
		if m.Machine == machine {
			return true
		}
	}
	return false
}

func routeOn(c coord.FleetCapability, machine string) *coord.CapabilityRoute {
	for _, r := range c.Possible {
		if r.Machine == machine {
			return &r
		}
	}
	return nil
}

func filepathBase(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// stderrOf runs f and returns what it wrote to stderr: the coordinator's
// log, which runs in this process.
func stderrOf(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	done := make(chan string)
	go func() {
		var b bytes.Buffer
		_, _ = io.Copy(&b, r)
		done <- b.String()
	}()
	f()
	os.Stderr = old
	w.Close()
	return <-done
}
