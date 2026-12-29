// Package management owns the shared API and reconciliation lifecycle.
package management

import (
	"context"
	"github.com/hakopod/hakopod/internal/api"
	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
	"github.com/hakopod/hakopod/internal/worker"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Start configures the canonical runtime and starts bounded workers. Cancel ctx
// before calling wait. Both distribution entry points use this lifecycle.
func Start(ctx context.Context, server *api.Server, domain string, rollout time.Duration) (http.Handler, func()) {
	db, kube := server.Store, server.Cluster
	db.ValidateDeployment = func(ctx context.Context, app store.Application, next spec.Application) error {
		if spec.HasActiveActions(next) {
			if err := db.RequireActions(ctx, app.Project, app.Environment); err != nil {
				return err
			}
		}
		if err := kube.ValidateWorkloadSecrets(ctx, app.Project, app.Environment, next); err != nil {
			return err
		}
		return kube.ValidateDelivery(ctx, cluster.Target{ApplicationID: app.ID, Project: app.Project, Environment: app.Environment, Spec: next, Revision: app.Revision})
	}
	server.ConfigureSecretProviders()
	server.ConfigureDatabaseBindings()
	server.ConfigureModels(domain)
	server.ConfigureActions()
	db.ProtectedDomains = []string{domain}
	if dashboard, err := url.Parse(server.Auth.PublicURL); err == nil {
		db.ProtectedDomains = append(db.ProtectedDomains, strings.ToLower(dashboard.Hostname()))
	}
	handler := server.Handler()
	worker := &worker.Worker{Store: db, Cluster: kube, ManagedPlatforms: server.ManagedPlatformRuntime, Concurrency: 2, Timeout: rollout*3 + time.Minute}
	var wg sync.WaitGroup
	for _, run := range []func(context.Context){worker.Run, worker.Resync, server.RunSources, server.RunPlatform, server.RunBuilds, server.RunPlatformMigrations, server.RunBackups, server.RunPlatformRecovery, server.RunManagedDatabases, server.RunExternalDatabases, server.RunModels, server.RunShowcase, server.RunAlarms, server.RunSiteChecks, server.RunAdvisories, server.RunNotifications, server.RunSlack, server.RunSlackCloudEvents, server.RunRequests, server.RunActions, server.RunInvocations, server.RunSessions, server.RunAppLogs, server.RunAgentAccess} {
		wg.Add(1)
		go func(run func(context.Context)) { defer wg.Done(); run(ctx) }(run)
	}
	return handler, func() { server.CloseTerminals(); wg.Wait() }
}
