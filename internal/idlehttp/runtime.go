package idlehttp

import (
	"context"
	"errors"
	"github.com/hakopod/hakopod/internal/cluster"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
	"time"
)

type Service struct {
	Store   *store.Store
	Cluster *cluster.Client
}

type IdleScope struct{ Project, Environment string }
type IdleHTTPService struct {
	ApplicationID, Project, Environment, Service string
	Revision                                     int64
	Hosts                                        []string
}

var ErrIdleIneligible = cluster.ErrIdleIneligible

// IdleHTTPServices accepts trusted scopes from the embedding product only.
// No workload credentials or configuration values are exposed to the gateway.
func (s *Service) IdleHTTPServices(ctx context.Context, scopes []IdleScope) ([]IdleHTTPService, error) {
	if s.Cluster == nil || len(scopes) > 32 {
		return nil, ErrIdleIneligible
	}
	result := []IdleHTTPService{}
	for _, scope := range scopes {
		apps, cursor, err := s.Store.ApplicationPage(ctx, scope.Project, scope.Environment, "")
		if err != nil {
			return nil, err
		}
		if cursor != "" {
			return nil, errors.New("idle scope exceeds application bound")
		}
		for _, app := range apps {
			for name := range app.Spec.Services {
				hosts, err := s.Cluster.IdleHTTPHosts(ctx, cluster.Target{ApplicationID: app.ID, Project: app.Project, Environment: app.Environment, Revision: app.Revision, Spec: app.Spec}, name)
				if errors.Is(err, ErrIdleIneligible) {
					continue
				}
				if err != nil {
					return nil, err
				}
				if len(result) >= 128 || len(hosts) > 64 {
					return nil, errors.New("idle HTTP route bound exceeded")
				}
				result = append(result, IdleHTTPService{ApplicationID: app.ID, Project: app.Project, Environment: app.Environment, Service: name, Revision: app.Revision, Hosts: hosts})
			}
		}
	}
	return result, nil
}
func idleTarget(app store.Application, target IdleHTTPService) (cluster.Target, error) {
	if app.ID != target.ApplicationID || app.Project != target.Project || app.Environment != target.Environment || app.Revision != target.Revision || app.Status != "healthy" {
		return cluster.Target{}, ErrIdleIneligible
	}
	normalized, err := spec.Normalize(app.Spec)
	if err != nil {
		return cluster.Target{}, err
	}
	return cluster.Target{ApplicationID: app.ID, Project: app.Project, Environment: app.Environment, Revision: app.Revision, Spec: normalized}, nil
}
func (s *Service) changeHTTPIdle(ctx context.Context, target IdleHTTPService, sleep bool) error {
	if s.Cluster == nil {
		return ErrIdleIneligible
	}
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.Store.WithRuntimeApplication(bounded, target.ApplicationID, func(app store.Application) error {
		current, err := idleTarget(app, target)
		if err != nil {
			return err
		}
		return s.Cluster.SetHTTPIdle(bounded, current, target.Service, sleep)
	})
}
func (s *Service) SleepHTTPService(ctx context.Context, target IdleHTTPService) error {
	return s.changeHTTPIdle(ctx, target, true)
}
func (s *Service) WakeHTTPService(ctx context.Context, target IdleHTTPService) error {
	if err := s.ScaleUpHTTPService(ctx, target); err != nil {
		return err
	}
	if err := s.AwaitHTTPService(ctx, target); err != nil {
		return err
	}
	return s.ScaleUpHTTPService(ctx, target)
}

// ScaleUpHTTPService asks for the service's one replica and returns without
// waiting for it. Called again once the replica is ready, it clears the mark
// that the service is waking.
func (s *Service) ScaleUpHTTPService(ctx context.Context, target IdleHTTPService) error {
	return s.changeHTTPIdle(ctx, target, false)
}

// AwaitHTTPService waits until the service can take requests or ctx ends. It
// asks less often after the first seconds, so that services that never become
// ready cost the database and the Kubernetes API little.
func (s *Service) AwaitHTTPService(ctx context.Context, target IdleHTTPService) error {
	started := time.Now()
	for {
		app, err := s.Store.Application(ctx, target.ApplicationID)
		if err != nil {
			return err
		}
		current, err := idleTarget(app, target)
		if err != nil {
			return err
		}
		ready, err := s.Cluster.HTTPAwake(ctx, current, target.Service)
		if err != nil || ready {
			return err
		}
		wait := 250 * time.Millisecond
		if time.Since(started) > 5*time.Second {
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}
