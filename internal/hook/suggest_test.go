package hook

import (
	"strings"
	"testing"
)

// An export earlier on the line was dropped from the suggestion, so the
// job ran with no token, or against the wrong test database. It is passed
// by name, so its value never shows; a cd before it is the job's --cwd.
func TestSuggestionKeepsExportsAndTheDirectory(t *testing.T) {
	f := Check(`cd ~/Code/app && export TEST_DATABASE=app_test_2; TOKEN=$(jq -r .t creds.json); bin/rails test test/models/user_test.rb`, nil)
	if f == nil {
		t.Fatal("allowed")
	}
	got := Suggest(f, "app")
	want := `takt run --name "app: user_test" --cwd ~/Code/app --env TEST_DATABASE --env TOKEN -- bin/rails test test/models/user_test.rb`
	if got != want {
		t.Fatalf("suggest:\n got %s\nwant %s", got, want)
	}
	if strings.Contains(got, "app_test_2") || strings.Contains(got, "jq") {
		t.Fatalf("a value in the suggestion: %s", got)
	}
	if r := Reason(f, "app"); !strings.Contains(r, "Keep setting TEST_DATABASE, TOKEN before takt run") {
		t.Fatalf("reason: %s", r)
	}

	// Inline assignments stay as they were; nothing set earlier, no --env.
	f = Check(`RAILS_ENV=test bin/rails test test/models/user_test.rb`, nil)
	if got := Suggest(f, "app"); got != `takt run --name "app: user_test" --env RAILS_ENV=test -- bin/rails test test/models/user_test.rb` {
		t.Fatalf("inline: %s", got)
	}
	if r := Reason(f, "app"); strings.Contains(r, "Keep setting") {
		t.Fatalf("reason: %s", r)
	}
	// Over ssh, the other machine's cd and exports aren't this one's.
	f = Check(`ssh box 'cd x && export A=1 && cargo test'`, nil)
	if got := Suggest(f, "app"); strings.Contains(got, "--cwd") || strings.Contains(got, "--env") {
		t.Fatalf("ssh: %s", got)
	}
}
