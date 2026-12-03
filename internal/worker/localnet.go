package worker

import (
	"takt.now/takt/internal/link"
	"takt.now/takt/internal/model"
)

// localNetworkItem is the note a Mac reports while macOS's Local Network
// privacy keeps its worker off the LAN (link.LocalNetworkBlocked): it
// reached the coordinator another way (a tailnet), and the machine's
// status says what to allow so the LAN works too.
func localNetworkItem(blocked bool) (model.ReadyItem, bool) {
	if !blocked {
		return model.ReadyItem{}, false
	}
	return model.ReadyItem{
		What:   "Local Network",
		Detail: "macOS keeps takt off the local network: " + link.LocalNetworkFix,
		Info:   true,
	}, true
}
