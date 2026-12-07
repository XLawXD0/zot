package bot

// ConnectNotice composes the one-line "connected" notice a bot daemon
// sends its owner once per start, right after the transport connects.
// It names the provider/model the daemon started with so the owner can
// tell at a glance which backend answers.
func ConnectNotice(provider, model string) string {
	if provider != "" && model != "" {
		return "Zot terhubung — " + provider + "/" + model
	}
	return "Zot terhubung"
}
