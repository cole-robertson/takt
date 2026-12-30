package hook

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"takt.now/takt/internal/agentcli"
)

type herdrEvent struct {
	Cwd, SessionID, ConversationID, RootConversationID, AgentID, ParentAgentID string
	HookEventName                                                              string
	InvocationNum                                                              int
	Session                                                                    string   `json:"session_id"`
	Conversation                                                               string   `json:"conversation_id"`
	Roots                                                                      []string `json:"workspace_roots"`
}

// antigravity is the conversation the event says the terminal has open, or
// "". SessionStart runs for a new conversation only, so one reopened by ID
// or from the list is first known from PreInvocation, which runs before each
// model call: the first of a turn is enough. Helper agents run it too, with
// the conversation they work for as the root. Before 1.5.22 no event named
// the root, so there a PreInvocation may be a helper's.
func (e herdrEvent) antigravity() string {
	if e.RootConversationID != "" && e.RootConversationID != e.ConversationID {
		return ""
	}
	if e.HookEventName == "PreInvocation" && (e.RootConversationID == "" || e.InvocationNum > 0) {
		return ""
	}
	return e.ConversationID
}

// HerdrEvent handles providers with a recovery-only hook. Ignore messages,
// nested conversations and events that do not belong to an agent terminal.
func HerdrEvent(r io.Reader, getenv func(string) string, agent string, pid int) {
	if getenv("TAKT_JOB_ID") != "" || getenv("HC_TERMINAL_ID") == "" {
		return
	}
	var event herdrEvent
	if json.NewDecoder(io.LimitReader(r, 4<<20)).Decode(&event) != nil || event.AgentID != "" || event.ParentAgentID != "" {
		return
	}
	id := event.SessionID
	switch agent {
	case "Antigravity":
		if id = event.antigravity(); id == "" {
			return
		}
	case "Cursor":
		id = event.Session
		if id == "" {
			id = event.Conversation
		}
		if event.Cwd == "" && len(event.Roots) == 1 {
			event.Cwd = event.Roots[0]
		}
	case "Copilot", "OpenCode", "Amp":
	default:
		return
	}
	herdrResume(getenv, agent, pid, input{HookEventName: "SessionStart", SessionID: id, Cwd: event.Cwd})
}

// HerdrLaunch reports the conversation that argv is about to reopen, from
// the process that becomes the agent. An agent may run no hook until the next
// message, and a restart before that would lose the conversation.
func HerdrLaunch(getenv func(string) string, argv []string, pid int) {
	agent, id := resumedConversation(argv)
	if id == "" || getenv("TAKT_JOB_ID") != "" {
		return
	}
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	herdrResume(getenv, agent, pid, input{HookEventName: "SessionStart", SessionID: id, Cwd: cwd})
}

// resumedConversation is the agent and conversation of a command that only
// reopens a conversation by its ID.
func resumedConversation(argv []string) (agent, id string) {
	if len(argv) < 2 {
		return "", ""
	}
	a, ok := agentcli.Command(filepath.Base(argv[0]))
	if !ok || !a.IsResume(argv[1:]) {
		return "", ""
	}
	return a.Name, argv[len(argv)-1]
}

// A kept Herdr terminal needs an authenticated OSC 7577 report from the
// long-lived agent. Its icon and working directory don't identify a conversation.
// Never replay a prompt, shell command, or permission override from the event.
func herdrResume(getenv func(string) string, agent string, pid int, in input) {
	if runtime.GOOS != "linux" || getenv("HC_TERMINAL_ID") == "" || getenv("TAKT_AGENTS") == "off" || getenv("TAKT_HERDR_RESUME") == "off" {
		return
	}
	token := getenv("OSC7577_TOKEN")
	if isScrubbedToken(token) {
		token = loadHerdrToken(getenv, pid)
	}
	if isScrubbedToken(token) || in.HookEventName != "SessionStart" {
		return
	}
	if parent := getenv("CODEX_THREAD_ID"); parent != "" && parent != in.SessionID {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	report := resumeReport(exe, agent, pid, in.SessionID, in.Cwd, token, time.Now().Unix(), getenv("TAKT_HERDR_PROFILE"), getenv("TAKT_HERDR_ORIGIN"))
	if report == "" {
		return
	}
	// stdout is the hook JSON channel. Only write to the controlling terminal.
	tty, err := resumeTTY(pid)
	if err != nil {
		return
	}
	defer tty.Close()
	_, _ = tty.WriteString(report)
}

// isScrubbedToken reports whether token is empty or replaced in-place with
// asterisks (as Codex 0.180+ does to OSC7577_TOKEN at startup).
func isScrubbedToken(token string) bool {
	return token == "" || strings.Trim(token, "*") == ""
}

func herdrTokenDir(getenv func(string) string) string {
	if rt := getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(rt) {
		return filepath.Join(rt, "takt", "herdr-tokens")
	}
	rt := fmt.Sprintf("/run/user/%d", os.Getuid())
	if fi, err := os.Stat(rt); err == nil && fi.IsDir() {
		return filepath.Join(rt, "takt", "herdr-tokens")
	}
	return ""
}

// SaveHerdrToken stashes OSC7577_TOKEN in a private 0600 runtime file before
// execing Codex, because Codex 0.180+ overwrites OSC7577_TOKEN in environ with
// asterisks before running SessionStart hooks. Bound to both PID and terminal ID.
func SaveHerdrToken(getenv func(string) string, agent string, pid int) {
	if runtime.GOOS != "linux" || agent != "codex" || pid <= 1 {
		return
	}
	if getenv("TAKT_JOB_ID") != "" || getenv("TAKT_AGENTS") == "off" || getenv("TAKT_HERDR_RESUME") == "off" {
		return
	}
	termID := getenv("HC_TERMINAL_ID")
	sess := getenv("TAKT_AGENT_SESSION")
	token := getenv("OSC7577_TOKEN")
	if termID == "" || !accountID.MatchString(sess) || isScrubbedToken(token) || strings.ContainsAny(termID+token, "\r\n\x00") {
		return
	}
	dir := herdrTokenDir(getenv)
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	sweepHerdrTokens(dir)
	tmp, err := os.CreateTemp(dir, ".tok-*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	_, err = fmt.Fprintf(tmp, "%d\n%s\n%s\n", pid, termID, token)
	if err != nil || tmp.Chmod(0o600) != nil || tmp.Close() != nil {
		return
	}
	_ = os.Rename(tmp.Name(), filepath.Join(dir, sess))
}

func loadHerdrToken(getenv func(string) string, pid int) string {
	if runtime.GOOS != "linux" || pid <= 1 {
		return ""
	}
	termID := getenv("HC_TERMINAL_ID")
	sess := getenv("TAKT_AGENT_SESSION")
	if termID == "" || !accountID.MatchString(sess) {
		return ""
	}
	dir := herdrTokenDir(getenv)
	if dir == "" {
		return ""
	}
	path := filepath.Join(dir, sess)
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 3 || lines[0] != strconv.Itoa(pid) || lines[1] != termID || isScrubbedToken(lines[2]) {
		return ""
	}
	return lines[2]
}

func sweepHerdrTokens(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		first, _, _ := strings.Cut(string(data), "\n")
		pid, err := strconv.Atoi(first)
		if err != nil || pid <= 1 {
			_ = os.Remove(path)
			continue
		}
		if _, err := os.Stat(fmt.Sprintf("/proc/%d", pid)); os.IsNotExist(err) {
			_ = os.Remove(path)
		}
	}
}

var accountID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,47}$`)

func resumeReport(exe, agent string, pid int, id, cwd, token string, now int64, profile, origin string) string {
	if pid <= 1 || !strings.HasPrefix(cwd, "/") || strings.ContainsRune(cwd, 0) || isScrubbedToken(token) {
		return ""
	}
	argv := []string{exe, "agent"}
	if profile != "" {
		if !accountID.MatchString(profile) {
			return ""
		}
		argv = append(argv, "--account", profile)
	} else if origin != "" {
		if !accountID.MatchString(origin) {
			return ""
		}
		argv = append(argv, "--resume-account", origin)
	}
	argv = append(argv, "--")
	i := slices.IndexFunc(agentcli.All, func(a agentcli.Agent) bool { return a.Name == agent })
	if i < 0 {
		return ""
	}
	a := agentcli.All[i]
	args := a.Resume(id)
	if len(args) == 0 {
		return ""
	}
	argv = append(argv, a.Commands[0])
	if a.ID == "codex" {
		argv = append(argv, "--no-daemon")
	}
	argv = append(argv, args...)
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	for i, s := range argv {
		argv[i] = enc(s)
	}
	body := fmt.Sprintf("pid=%d:time=%d:argv=%s:cwd=%s", pid, now, strings.Join(argv, ","), enc(cwd))
	mac := sha256.Sum256([]byte(body + ":" + token))
	return fmt.Sprintf("\033]7577;%s:mac=%x\033\\", body, mac)
}
