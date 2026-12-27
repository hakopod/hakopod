package spec

import (
	"slices"
	"strings"
	"testing"
)

func rakazoOptions(values map[string]string) TemplateOptions {
	merged := map[string]string{"owner-email": "owner@example.com"}
	for key, value := range values {
		merged[key] = value
	}
	return TemplateOptions{Name: "agents", Public: true, StorageGiB: 7, SiteURL: "https://agents.example.com", Values: merged}
}

func TestRakazoModelChoices(t *testing.T) {
	base := []string{"database-app-password", "database-password", "encryption-key", "owner-password", "screen-secret", "session-secret"}
	for source, want := range map[string]struct{ provider, secret string }{
		"later": {}, "hakopod": {provider: "local"},
		"anthropic": {"anthropic", "ANTHROPIC_API_KEY"}, "openrouter": {"openrouter", "OPENROUTER_API_KEY"},
	} {
		t.Run(source, func(t *testing.T) {
			options := rakazoOptions(map[string]string{"model-source": source, "model-name": "brain"})
			options.ModelContext = RakazoMinimumContext
			app, err := PlanTemplate("rakazo", options)
			if err != nil {
				t.Fatal(err)
			}
			required := slices.Clone(base)
			if want.secret != "" {
				required = append(required, "provider-key")
				slices.Sort(required)
			}
			if got := TemplateSecretNames(app); !slices.Equal(got, required) {
				t.Fatalf("required secrets = %v, want %v", got, required)
			}
			for name, service := range app.Services {
				calls := name == "api" || name == "worker"
				if UsesModelGateway(service) != (calls && source == "hakopod") {
					t.Fatalf("%s has the wrong model access", name)
				}
				if _, secret := service.Secrets[want.secret]; want.secret != "" && secret != calls {
					t.Fatalf("%s has the wrong provider key access", name)
				}
				if calls && service.Env["PI_DEFAULT_PROVIDER"] != want.provider {
					t.Fatalf("%s uses provider %q", name, service.Env["PI_DEFAULT_PROVIDER"])
				}
				if service.Public != (name == "main") {
					t.Fatalf("%s public = %v", name, service.Public)
				}
				for _, value := range service.Env {
					if strings.Contains(value, "{{") || strings.Contains(value, "catalog.example.test") {
						t.Fatalf("%s keeps a placeholder", name)
					}
				}
			}
			if source == "hakopod" {
				worker := app.Services["worker"]
				if worker.Env["RAKAZO_LOCAL_MODELS"] != "brain" || worker.Env["RAKAZO_LOCAL_CONTEXT_WINDOW"] != "16384" || worker.Env["MODEL_STREAM_TIMEOUT_MS"] != rakazoModelWaitMS || !slices.Equal(worker.Bindings["RAKAZO_LOCAL_MODELS_API_KEY"].Models, []string{"brain"}) {
					t.Fatal("the worker is not connected to the chosen model")
				}
			}
		})
	}
}

// The database owner's login, the owner account's password and the session
// secret stay with the services that need them.
func TestRakazoKeepsAgentsApartFromTheServer(t *testing.T) {
	app, err := PlanTemplate("rakazo", rakazoOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string][]string{"database-password": {"db", "setup"}, "owner-password": {"setup"}, "session-secret": {"api", "setup"}, "encryption-key": {"api", "setup", "worker"}}
	for name, service := range app.Services {
		for _, ref := range SecretReferences(EffectiveService(app, service)) {
			if services, limited := allowed[ref.Ref]; limited && !slices.Contains(services, name) {
				t.Errorf("%s can read %s", name, ref.Ref)
			}
		}
	}
	for _, name := range []string{"api", "worker"} {
		env := app.Services[name].Env
		if env["SANDBOX_PROVIDER"] != "none" || env["USER_DEVICES_ENABLED"] != "false" || env["ANALYTICS_PROVIDER"] != "none" {
			t.Errorf("%s allows computers, devices or analytics", name)
		}
	}
	if app.Services["api"].Env["SIGNUPS_ENABLED"] != "false" || app.Volumes["data"].SizeGiB != 7 || app.Services["db"].Volume.SizeGiB != 7 {
		t.Error("sign-up is open or the storage choice is ignored")
	}
}

func TestRakazoRefusesUnusableChoices(t *testing.T) {
	for name, change := range map[string]func(*TemplateOptions){
		"no email":      func(o *TemplateOptions) { delete(o.Values, "owner-email") },
		"display name":  func(o *TemplateOptions) { o.Values["owner-email"] = "Me <owner@example.com>" },
		"no model":      func(o *TemplateOptions) { o.Values["model-name"] = "" },
		"invalid model": func(o *TemplateOptions) { o.Values["model-name"] = "a,b" },
		"small context": func(o *TemplateOptions) { o.ModelContext = RakazoMinimumContext - 1 },
		"no address":    func(o *TemplateOptions) { o.SiteURL = "" },
	} {
		options := rakazoOptions(map[string]string{"model-source": "hakopod", "model-name": "brain"})
		options.ModelContext = RakazoMinimumContext
		change(&options)
		if _, err := PlanTemplate("rakazo", options); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	secrets := map[string]string{}
	required := []string{"database-app-password", "database-password", "encryption-key", "owner-password", "screen-secret", "session-secret"}
	for i, name := range required {
		secrets[name] = strings.Repeat(string(rune('a'+i)), 40)
	}
	if err := ValidateTemplateSecretSet("rakazo", required, secrets); err != nil {
		t.Fatal(err)
	}
	secrets["screen-secret"] = secrets["session-secret"]
	if ValidateTemplateSecretSet("rakazo", required, secrets) == nil {
		t.Error("equal secrets were accepted")
	}
}
