package api

import (
	"fmt"
	"github.com/hakopod/hakopod/internal/store"
	"net/http"
	"slices"
)

func installationAdministrator(p store.Principal) bool {
	return p.IsAdmin() && p.IsHuman() && p.CredentialType == "browser" || p.CanUseInstallationAgentAdministration()
}
func installationOwnerAuthority(p store.Principal) bool {
	return p.IsSuperAdmin() || p.Owner && p.CanUseInstallationAgentAdministration()
}

// agentInstallationCredentials guards changes that handle a secret, and those
// that decide where sign-in links, reset links or sign-ins go: whoever receives
// them can become an owner, without a stored secret being involved.
func agentInstallationCredentials(w http.ResponseWriter, r *http.Request, sensitive bool) bool {
	p := who(r)
	if sensitive && (p.CredentialType == "machine" || p.CredentialType == "cli") && (!p.CanUseInstallationAgentAdministration() || !slices.Contains(p.Permissions, "agent:credentials")) {
		failure(w, fmt.Errorf("%w: this needs the agent:credentials permission on an installation connection", store.ErrForbidden))
		return false
	}
	return true
}
