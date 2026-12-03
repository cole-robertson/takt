//go:build !windows

package worker

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
)

// noImageBrowser is the job's failure when it asks for a browser its image
// lacks. Every machine builds the same image, so retrying elsewhere can't
// help. The browser belongs in the devcontainer, never in a Dockerfile that
// may be the project's production image. source is what the image came
// from (model.Container.Source).
func noImageBrowser(source string) string {
	const apt = " (Debian: apt install chromium chromium-driver)"
	if strings.Contains(source, "devcontainer") {
		return "this job asks for a browser, but its image has none: add Chromium to the project's devcontainer (.devcontainer), the image Takt runs jobs in, not to its production Dockerfile" + apt
	}
	why := "this job asks for a browser, but its image (from " + source + ") has none: add a .devcontainer with the tools CI needs, Chromium included" + apt + ", rather than putting a browser in a production Dockerfile"
	if source == "takt.yml" {
		return why + ", and set takt.yml's image to .devcontainer"
	}
	return why + "; Takt runs jobs in a project's .devcontainer when it has one"
}

// browserScript prints "browser" when the image has a Chromium on its PATH
// or in Playwright's cache under its user's home, and "none" otherwise.
const browserScript = `for b in chromium chromium-browser google-chrome google-chrome-stable chrome-headless-shell; do
  command -v "$b" >/dev/null 2>&1 && { echo browser; exit 0; }
done
for d in "${PLAYWRIGHT_BROWSERS_PATH:-$HOME/.cache/ms-playwright}"/chromium*; do
  [ -e "$d" ] && { echo browser; exit 0; }
done
echo none`

// probeImageBrowser runs browserScript in image as its own user. ok is
// false when the probe itself failed, which says nothing about the image.
var probeImageBrowser = func(ctx context.Context, image string) (has, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := docker(ctx, "run", "--rm", "--network", "none", "--entrypoint", "sh", image, "-c", browserScript)
	switch {
	case err != nil:
		return false, false
	case strings.HasSuffix(out, "browser"):
		return true, true
	case strings.HasSuffix(out, "none"):
		return false, true
	}
	return false, false
}

// browserImageID names the image's cache entry (imageID; tests fake it).
var browserImageID = imageID

// imageBrowsers caches each image's answer by its ID: images are
// content-addressed, so one probe per image on this machine is enough.
var imageBrowsers = struct {
	sync.Mutex
	has map[string]bool
}{has: map[string]bool{}}

// imageBrowserFailure is the job's failure reason when it asks for a browser
// (or Chrome) and image has none, and "" otherwise. A probe that fails
// lets the job run: the job itself then says what is wrong.
func imageBrowserFailure(ctx context.Context, image, source string, features []string, out io.Writer) string {
	if !slices.Contains(features, "browser") && !slices.Contains(features, "chrome") {
		return ""
	}
	id := browserImageID(ctx, image)
	cacheable := id != lowerName(image) // imageID falls back to the name
	imageBrowsers.Lock()
	has, known := imageBrowsers.has[id]
	imageBrowsers.Unlock()
	if !cacheable || !known {
		var ok bool
		if has, ok = probeImageBrowser(ctx, image); !ok {
			fmt.Fprintf(out, "takt: could not check %s for a browser; running the job anyway\n", image)
			return ""
		}
		if cacheable {
			imageBrowsers.Lock()
			imageBrowsers.has[id] = has
			imageBrowsers.Unlock()
		}
	}
	if !has {
		return noImageBrowser(source)
	}
	return ""
}
