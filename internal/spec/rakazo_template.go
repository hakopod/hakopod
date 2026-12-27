package spec

import (
	"fmt"
	"net/mail"
	"strconv"
)

// RakazoMinimumContext is the smallest context a Hakopod model needs for
// Personal Agents. An agent's first request is about 3,100 tokens and the next
// one about 7,500, and Rakazo keeps up to 4,096 for the answer. The rest holds
// the conversation and the results of tools.
const RakazoMinimumContext = 16384

// rakazoModelWaitMS is how long an agent waits for a Hakopod model to start or
// go on answering. A CPU can need many minutes to read a long conversation, and
// requests wait their turn. Rakazo's own limits are two and three minutes.
const rakazoModelWaitMS = "1800000"

// configureRakazoTemplate connects the chosen model to the two services that
// call it. Without a choice, the owner adds a provider after signing in.
func configureRakazoTemplate(app *Application, o TemplateOptions, values map[string]string) error {
	email := values["owner-email"]
	if parsed, err := mail.ParseAddress(email); err != nil || parsed.Address != email || len(email) > 254 {
		return fmt.Errorf("owner-email: use a single email address without a display name")
	}
	source := values["model-source"]
	if source == "hakopod" {
		if !namePattern.MatchString(values["model-name"]) {
			return fmt.Errorf("model-name: use the name of a chat model you deployed under Models")
		}
		if o.ModelContext < RakazoMinimumContext {
			return fmt.Errorf("model-name: agents need a model with a context of at least %d tokens; this one has %d. Raise it on the model's page, or choose another model", RakazoMinimumContext, o.ModelContext)
		}
	}
	for _, name := range []string{"api", "worker"} {
		service := app.Services[name]
		switch source {
		case "hakopod":
			model := values["model-name"]
			service.Env["PI_DEFAULT_PROVIDER"] = "local"
			service.Env["PI_DEFAULT_MODEL"] = model
			service.Env["PI_DEFAULT_CREDENTIALS"] = "host"
			service.Env["RAKAZO_LOCAL_MODELS"] = model
			service.Env["MODEL_STREAM_TIMEOUT_MS"] = rakazoModelWaitMS
			service.Env["MODEL_STREAM_IDLE_TIMEOUT_MS"] = rakazoModelWaitMS
			service.Env["RAKAZO_LOCAL_CONTEXT_WINDOW"] = strconv.FormatInt(o.ModelContext, 10)
			service.Bindings["RAKAZO_LOCAL_MODELS_URL"] = Binding{ModelGateway: ModelGatewayURL}
			service.Bindings["RAKAZO_LOCAL_MODELS_API_KEY"] = Binding{ModelGateway: ModelGatewayKey, Models: []string{model}}
		case "anthropic":
			service.Env["PI_DEFAULT_PROVIDER"] = "anthropic"
			service.Secrets["ANTHROPIC_API_KEY"] = SecretRef{Ref: "provider-key"}
		case "openrouter":
			service.Env["PI_DEFAULT_PROVIDER"] = "openrouter"
			service.Secrets["OPENROUTER_API_KEY"] = SecretRef{Ref: "provider-key"}
		}
		app.Services[name] = service
	}
	return nil
}
