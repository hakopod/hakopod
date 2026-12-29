package api

import (
	"errors"
	"net/http"

	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/pelletier/go-toml/v2"
)

// Conversion stages uploaded sensitive environment values as scoped secrets.
// The generated draft must still pass planning and revision checks to deploy.
func (s *Server) convertCompose(w http.ResponseWriter, r *http.Request) {
	var in struct {
		EnvFiles         map[string]string `json:"env_files,omitempty"`
		Project          string            `json:"project"`
		Environment      string            `json:"environment"`
		Name             string            `json:"name"`
		YAML             string            `json:"yaml"`
		DockerRun        string            `json:"docker_run"`
		Variables        map[string]string `json:"variables"`
		ApplicationID    string            `json:"application_id"`
		ExpectedRevision *int64            `json:"expected_revision"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !validScope(in.Project, in.Environment) {
		problem(w, 400, "missing_context", "Choose a project and environment")
		return
	}
	if (in.YAML == "") == (in.DockerRun == "") {
		problem(w, 400, "invalid_request", "Provide a Compose document in yaml or a command in docker_run, not both")
		return
	}
	var base *spec.Application
	var revision int64
	if in.ApplicationID != "" {
		current, ok := s.authorizedApp(w, r, in.ApplicationID, "deployments:write")
		if !ok {
			return
		}
		if current.Project != in.Project || current.Environment != in.Environment {
			failure(w, store.ErrForbidden)
			return
		}
		if in.ExpectedRevision == nil || *in.ExpectedRevision != current.Revision {
			problem(w, 409, "stale_revision", "The application changed. Reload it before adding services.")
			return
		}
		base = &current.Spec
		revision = current.Revision
		in.Name = current.Name
	}
	bind := func(string, string) string { return "envfile-" + store.NewID() }
	var result spec.ComposeImport
	var err error
	code := "invalid_compose"
	if in.DockerRun != "" {
		code = "invalid_docker_run"
		result, err = spec.ImportDockerRun(in.DockerRun, in.Name, in.Variables, base, in.EnvFiles, bind)
	} else {
		result, err = spec.ImportComposeWithEnvironmentFiles([]byte(in.YAML), in.Name, in.Variables, base, in.EnvFiles, bind)
	}
	if err != nil {
		problem(w, 400, code, err.Error())
		return
	}
	if !who(r).Allows("deployments:write", in.Project, in.Environment, result.Spec.Name) {
		failure(w, store.ErrForbidden)
		return
	}
	if base == nil {
		_, err = s.Store.FindApplication(r.Context(), in.Project, in.Environment, result.Spec.Name)
		if err == nil {
			problem(w, 409, "application_exists", "This application already exists. Open its configuration to add services to it.")
			return
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			failure(w, err)
			return
		}
	}
	result.Spec, err = s.saveImportedEnvironment(r.Context(), who(r), in.Project, in.Environment, in.Name, result.Spec, result.Secrets)
	if err != nil {
		failure(w, err)
		return
	}
	encoded, err := toml.Marshal(result.Spec)
	if err != nil {
		failure(w, err)
		return
	}
	result.TOML = string(encoded)
	write(w, 200, map[string]any{"spec": result.Spec, "toml": result.TOML, "warnings": result.Warnings, "expected_revision": revision, "application_id": in.ApplicationID})
}
