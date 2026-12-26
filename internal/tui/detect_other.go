//go:build !windows && !darwin

package tui

// Standard installations and portable desktop builds.
func platformPlayers() map[int]string {
	found := make(map[int]string)
	for _, id := range localPlayers {
		for _, dir := range []string{"/usr/local/bin", "/usr/bin", "/snap/bin"} {
			if file := playerInDir(dir, playerExecutables(id)); file != "" {
				found[id] = file
				break
			}
		}
	}
	return found
}
