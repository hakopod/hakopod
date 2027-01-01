package api

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/hakopod/hakopod/internal/store"
)

// Called only after the GitLab integration authenticates its Pipeline Hook.
// The worker re-fetches pipeline identity, committed CI bytes and job artifact.
func (s *Server) enqueueGitLabBuildWebhook(ctx context.Context, body []byte, delivery string, connections ...string) error {
	connectionID := selectedGitConnection("gitlab", connections...)
	if connectionID != defaultGitConnection("gitlab") {
		delivery = connectionID + ":" + delivery
	}
	var payload struct {
		Kind    string `json:"object_kind"`
		Project struct {
			Path string `json:"path_with_namespace"`
		} `json:"project"`
		Attributes struct {
			ID     int64  `json:"id"`
			SHA    string `json:"sha"`
			Ref    string `json:"ref"`
			Source string `json:"source"`
			Status string `json:"status"`
			Tag    bool   `json:"tag"`
		} `json:"object_attributes"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Kind != "pipeline" || !validSourceRepository("gitlab", payload.Project.Path) || payload.Attributes.ID <= 0 || !commitPattern.MatchString(payload.Attributes.SHA) {
		return store.ErrInput
	}
	if payload.Attributes.Source != "push" || payload.Attributes.Tag || (payload.Attributes.Status != "success" && payload.Attributes.Status != "failed" && payload.Attributes.Status != "canceled" && payload.Attributes.Status != "skipped") {
		return nil
	}
	// Builds without an installed configuration come last, so they never use up
	// the bound of those that run.
	rows, err := s.Store.Pool.Query(ctx, `SELECT id,installed_revision=revision FROM build_configs WHERE connection_id=$3 AND config->>'provider'='gitlab' AND config->>'repository'=$1 AND config->>'branch'=$2 AND config->>'auto_build'='true' ORDER BY installed_revision=revision DESC,id LIMIT 101`, strings.ToLower(payload.Project.Path), payload.Attributes.Ref, connectionID)
	if err != nil {
		return err
	}
	ids, installed := []string{}, 0
	for rows.Next() {
		var id string
		var runs bool
		if err = rows.Scan(&id, &runs); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
		if runs {
			installed++
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if installed > 100 {
		return store.ErrInput
	}
	for _, id := range ids {
		c, err := s.readBuild(ctx, id)
		if err != nil {
			return err
		}
		if c.ConnectionID != connectionID || c.Provider != "gitlab" || !c.AutoBuild || c.Repository != strings.ToLower(payload.Project.Path) || c.Branch != payload.Attributes.Ref {
			continue
		}
		if c.InstalledRevision != c.Revision {
			if err = s.recordIgnoredPush(ctx, c, payload.Attributes.SHA); err != nil {
				return err
			}
			continue
		}
		if err = s.enqueueAutomaticBuild(ctx, c, gitlabBuildRequestID(c.ID, payload.Attributes.ID), payload.Attributes.SHA, payload.Attributes.ID, "gitlab-pipeline-"+delivery, body); err != nil {
			return err
		}
	}
	return nil
}
