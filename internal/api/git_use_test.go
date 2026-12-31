package api

import (
	"context"

	"github.com/hakopod/hakopod/internal/store"
)

// asAdmin returns a context for provider requests of an installation
// administrator, for tests of the request and not of who may send it.
func asAdmin(ctx context.Context) context.Context {
	return context.WithValue(ctx, principalKey{}, store.Principal{Admin: true, Permissions: []string{"admin"}})
}

func testGitUse(provider, connection, repository string) store.GitUse {
	return store.GitUse{Provider: provider, ConnectionID: connection, Repository: repository, Project: "demo", Environment: "development"}
}
