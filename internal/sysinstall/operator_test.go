package sysinstall

import (
	"strings"
	"testing"
)

// The polkit rule names the people by user name, so the session they are
// in now may restart Takt's services, and the group too, for later logins;
// a name that isn't one never reaches the JavaScript.
func TestPolkitRuleNamesPeople(t *testing.T) {
	r := PolkitRule("takt", []string{"ann", "root", `x"); evil("`, "bo.b"})
	for _, want := range []string{`["ann", "bo.b"].indexOf(subject.user) >= 0`, `subject.isInGroup("takt")`, `unit == "takt.service"`, `verb == "restart"`} {
		if !strings.Contains(r, want) {
			t.Errorf("the rule lacks %q:\n%s", want, r)
		}
	}
	if strings.Contains(r, "evil") || strings.Contains(r, `"root"`) {
		t.Errorf("the rule names someone it mustn't:\n%s", r)
	}
	if r := PolkitRule("takt", nil); !strings.Contains(r, "[].indexOf") {
		t.Errorf("no people:\n%s", r)
	}
}
