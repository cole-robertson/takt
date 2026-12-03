package main

import "testing"

// softwareupdate -l lists the Command Line Tools once the marker file is
// there; the setup installs the newest that isn't a beta.
func TestCLTLabel(t *testing.T) {
	cases := []struct{ list, want string }{
		{`Software Update Tool

Finding available software
Software Update found the following new or updated software:
* Label: Command Line Tools for Xcode-15.3
	Title: Command Line Tools for Xcode, Version: 15.3, Size: 707633KiB, Recommended: YES,
* Label: Command Line Tools for Xcode-16.0
	Title: Command Line Tools for Xcode, Version: 16.0, Size: 751232KiB, Recommended: YES,
* Label: Command Line Tools beta 2 for Xcode-16.1
	Title: Command Line Tools beta 2 for Xcode, Version: 16.1, Size: 751232KiB, Recommended: YES,
* Label: macOS Sequoia 15.1-24B83
`, "Command Line Tools for Xcode-16.0"},
		{`Software Update found the following new or updated software:
   * Command Line Tools (macOS Mojave version 10.14) for Xcode-10.3
	Command Line Tools (macOS Mojave version 10.14) for Xcode (10.3), 199140K [recommended]
`, "Command Line Tools (macOS Mojave version 10.14) for Xcode-10.3"},
		{"* Label: Command Line Tools for Xcode-16.10\n* Label: Command Line Tools for Xcode-16.9\n", "Command Line Tools for Xcode-16.10"},
		{"* Label: Command Line Tools beta 1 for Xcode-17.0\n", "Command Line Tools beta 1 for Xcode-17.0"},
		{"No new software available.\n", ""},
	}
	for i, c := range cases {
		if got := cltLabel(c.list); got != c.want {
			t.Errorf("%d: got %q, want %q", i, got, c.want)
		}
	}
}
