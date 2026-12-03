//go:build !windows

package worker

import (
	"context"
	"io"
	"strings"
	"testing"
)

// fakeBrowserImages fakes the image probe: has says which images have a
// browser, missing ones fail to probe, and probes counts each run.
func fakeBrowserImages(t *testing.T, has map[string]bool) map[string]int {
	t.Helper()
	probes := map[string]int{}
	oldProbe, oldID := probeImageBrowser, browserImageID
	probeImageBrowser = func(_ context.Context, image string) (bool, bool) {
		probes[image]++
		b, ok := has[image]
		return b, ok
	}
	browserImageID = func(_ context.Context, image string) string { return "id-" + image }
	imageBrowsers.Lock()
	imageBrowsers.has = map[string]bool{}
	imageBrowsers.Unlock()
	t.Cleanup(func() { probeImageBrowser, browserImageID = oldProbe, oldID })
	return probes
}

func TestAJobAskingForABrowserFailsWhenItsImageHasNone(t *testing.T) {
	probes := fakeBrowserImages(t, map[string]bool{"with": true, "without": false})
	ctx := context.Background()
	const dc = ".devcontainer/devcontainer.json"

	if why := imageBrowserFailure(ctx, "without", dc, []string{"browser"}, io.Discard); why != noImageBrowser(dc) {
		t.Fatalf("an image without a browser: %q", why)
	}
	if why := imageBrowserFailure(ctx, "without", dc, []string{"chrome"}, io.Discard); why != noImageBrowser(dc) {
		t.Fatalf("chrome from an image without a browser: %q", why)
	}
	if why := imageBrowserFailure(ctx, "with", dc, []string{"linux", "browser"}, io.Discard); why != "" {
		t.Fatalf("an image with a browser: %q", why)
	}
	if why := imageBrowserFailure(ctx, "with", dc, []string{"browser"}, io.Discard); why != "" {
		t.Fatalf("an image with a browser, cached: %q", why)
	}
	if probes["without"] != 1 || probes["with"] != 1 {
		t.Fatalf("each image should be probed once, then cached: %v", probes)
	}

	if why := imageBrowserFailure(ctx, "without", dc, []string{"linux"}, io.Discard); why != "" || probes["without"] != 1 {
		t.Fatalf("a job not asking for a browser was checked: %q, %v", why, probes)
	}
}

// The fix is always the devcontainer: a project's Dockerfile is often its
// production image, where a browser is only weight.
func TestNoImageBrowserPointsAtTheDevcontainer(t *testing.T) {
	for _, source := range []string{".devcontainer/devcontainer.json", "Dockerfile", "takt.yml"} {
		why := noImageBrowser(source)
		if !strings.Contains(why, ".devcontainer") || !strings.Contains(why, "apt install chromium") ||
			!strings.Contains(why, "not to its production Dockerfile") && !strings.Contains(why, "rather than putting a browser in a production Dockerfile") {
			t.Errorf("%s: %q", source, why)
		}
	}
	if why := noImageBrowser("takt.yml"); !strings.Contains(why, "set takt.yml's image to .devcontainer") {
		t.Errorf("takt.yml: %q", why)
	}
}

// A probe that fails (no shell in the image, Docker hiccup) says nothing
// about the image: the job runs, and the next job probes again.
func TestAFailedBrowserProbeRunsTheJobAndIsNotCached(t *testing.T) {
	probes := fakeBrowserImages(t, map[string]bool{})
	for range 2 {
		if why := imageBrowserFailure(context.Background(), "odd", "Dockerfile", []string{"browser"}, io.Discard); why != "" {
			t.Fatalf("a failed probe failed the job: %q", why)
		}
	}
	if probes["odd"] != 2 {
		t.Fatalf("a failed probe was cached: %v", probes)
	}
}
