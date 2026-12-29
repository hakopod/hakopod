package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
)

func TestComposeConversionScopeRevisionAndNoMutation(t *testing.T) {
	db := sourceDatabase(t)
	ctx := context.Background()
	owner, err := db.Bootstrap(ctx, "compose-review")
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.Authenticate(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, kind := range []string{"writer", "reader", "foreign"} {
		project := "demo"
		permissions := []string{"deployments:read"}
		if kind != "reader" {
			permissions = append(permissions, "deployments:write")
		}
		if kind == "foreign" {
			project = "other"
			if _, err = db.Pool.Exec(ctx, "INSERT INTO projects(name) VALUES('other'); INSERT INTO environments(project,name) VALUES('other','development')"); err != nil {
				t.Fatal(err)
			}
		}
		_, key, e := db.CreateKey(ctx, p, store.KeyInput{Name: kind, Project: project, Environment: "development", Permissions: permissions, ExpiresAt: time.Now().Add(time.Hour)})
		if e != nil {
			t.Fatal(e)
		}
		keys[kind] = key
	}
	s := &Server{Store: db}
	handler := s.Handler()
	input := map[string]any{"project": "demo", "environment": "development", "name": "imported", "yaml": "services:\n  api:\n    image: busybox:stable\n    command: [sleep, '3600']\n"}
	result := gitConnectionCall(t, handler, keys["writer"], "POST", "/compose/convert", input, 200)
	if result["expected_revision"] != float64(0) || !strings.Contains(result["toml"].(string), "busybox:stable") {
		t.Fatal("missing draft")
	}
	gitConnectionCall(t, handler, keys["reader"], "POST", "/compose/convert", input, 403)
	gitConnectionCall(t, handler, keys["foreign"], "POST", "/compose/convert", input, 403)
	var count int
	if err = db.Pool.QueryRow(ctx, "SELECT count(*) FROM applications").Scan(&count); err != nil || count != 0 {
		t.Fatal("conversion created an application", err)
	}
	app, err := spec.Parse([]byte(result["toml"].(string)))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Accept(ctx, p, "demo", "development", app, 0, "compose-fixture")
	if err != nil {
		t.Fatal(err)
	}
	input["application_id"] = d.ApplicationID
	input["expected_revision"] = 1
	input["yaml"] = "services:\n  worker:\n    image: busybox:stable\n"
	result = gitConnectionCall(t, handler, keys["writer"], "POST", "/compose/convert", input, 200)
	app, err = spec.Parse([]byte(result["toml"].(string)))
	if err != nil || len(app.Services) != 2 {
		t.Fatal("merge did not preserve services", err)
	}
	current, err := db.Application(ctx, d.ApplicationID)
	if err != nil || len(current.Spec.Services) != 1 || current.Revision != 1 {
		t.Fatal("conversion mutated stored application", err)
	}
	input["expected_revision"] = 0
	gitConnectionCall(t, handler, keys["writer"], "POST", "/compose/convert", input, 409)
	input["expected_revision"] = 1
	gitConnectionCall(t, handler, keys["foreign"], "POST", "/compose/convert", input, 403)
	input["yaml"] = "services:\n  api:\n    image: busybox:stable\n"
	gitConnectionCall(t, handler, keys["writer"], "POST", "/compose/convert", input, 400)
}

func TestDockerRunConversionStoresSecretsWithoutReturningThem(t *testing.T) {
	db := sourceDatabase(t)
	ctx := context.Background()
	key, err := db.Bootstrap(ctx, "docker-run-import")
	if err != nil {
		t.Fatal(err)
	}
	kube := templateSecretKube(t)
	handler := (&Server{Store: db, Cluster: kube, Auth: AuthConfig{EncryptionKey: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))}}).Handler()
	input := func(fields map[string]any) map[string]any {
		fields["project"], fields["environment"] = "demo", "development"
		return fields
	}
	const private = "correct-horse-battery"
	command := "docker run -d --name db -e POSTGRES_USER=app -e MB_DB_PASS='" + private + "2' -e POSTGRES_PASSWORD='" + private + "' -p 5432:5432 postgres:17"
	result := gitConnectionCall(t, handler, key, "POST", "/compose/convert", input(map[string]any{"docker_run": command}), 200)
	if strings.Contains(string(store.JSON(result)), private) {
		t.Fatal("the response contains the password")
	}
	app, err := spec.Parse([]byte(result["toml"].(string)))
	if err != nil || app.Name != "db" || app.Services["db"].Env["POSTGRES_USER"] != "app" || app.Services["db"].Secrets["POSTGRES_PASSWORD"].Ref == "" || app.Services["db"].Secrets["MB_DB_PASS"].Ref == "" {
		t.Fatal("the draft lost the service or its secret reference", err)
	}
	if items, err := kube.ListWorkloadSecrets(ctx, "demo", "development", "db"); err != nil || len(items) != 2 {
		t.Fatal("the passwords were not stored as application secrets", err)
	}
	for name, test := range map[string]struct {
		fields map[string]any
		code   string
	}{
		"parse error":    {map[string]any{"docker_run": "docker run --privileged -e DB_PASSWORD=" + private + " x"}, "invalid_docker_run"},
		"importer error": {map[string]any{"docker_run": "docker run -u root -e DB_PASSWORD=" + private + " x"}, "invalid_docker_run"},
		"two problems":   {map[string]any{"docker_run": "docker run --gpus all --privileged -e DB_PASSWORD=" + private + " x"}, "invalid_docker_run"},
		"broken quote":   {map[string]any{"docker_run": "docker run -e DB_PASSWORD='" + private + " x"}, "invalid_docker_run"},
		"both":           {map[string]any{"docker_run": command, "yaml": "services: {}"}, "invalid_request"},
		"neither":        {map[string]any{}, "invalid_request"},
		"compose error":  {map[string]any{"yaml": "services: {}", "name": "x"}, "invalid_compose"},
	} {
		body := string(store.JSON(gitConnectionCall(t, handler, key, "POST", "/compose/convert", input(test.fields), 400)))
		if !strings.Contains(body, `"`+test.code+`"`) || strings.Contains(body, private) {
			t.Fatalf("%s: wrong code or exposed value", name)
		}
	}
}
