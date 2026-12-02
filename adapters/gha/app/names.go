package app

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
)

// Names are one gha profile's names on the hub: its client, hub profile
// and owner (the engine labels runner containers with the owner).
type Names struct{ Client, Profile, Owner string }

// maxHubName is the hub's limit on profile names (and so on handles).
const maxHubName = 32

// NamesOf are profile id's names: Client, Profile and Owner ("gha") for the
// root profile, so runners of earlier single-profile runs are adopted;
// "gha-<id>" for an aux profile (shortened with a hash past the hub's 32
// characters).
func NamesOf(id string) Names {
	if id == config.DefaultProfile {
		return Names{Client, Profile, Owner}
	}
	n := Owner + "-" + id
	if len(n) > maxHubName {
		sum := sha256.Sum256([]byte(id))
		n = n[:maxHubName-9] + "-" + hex.EncodeToString(sum[:4])
	}
	return Names{n, n, n}
}

// StoreProfile is the job store's profile part: "root" for the root
// profile (the adapter's single-profile name, kept so its state survives),
// else the aux name.
func StoreProfile(id string) string {
	if id == config.DefaultProfile {
		return config.RootMetricsName
	}
	return id
}
