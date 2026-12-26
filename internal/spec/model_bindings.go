package spec

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
)

const (
	ModelGatewayURL = "url"
	ModelGatewayKey = "key"
)

// normalizeModelBinding accepts only the gateway address or this application's
// own key, and sorts the model names so equal bindings compare equal.
func normalizeModelBinding(b *Binding) error {
	if !reflect.DeepEqual(*b, Binding{ModelGateway: b.ModelGateway, Models: b.Models}) {
		return errors.New("model_gateway cannot be combined with other binding fields; keep only model_gateway and models")
	}
	switch b.ModelGateway {
	case ModelGatewayURL:
		if len(b.Models) > 0 {
			return errors.New(`models applies only to model_gateway = "key"; remove it from the address binding`)
		}
	case ModelGatewayKey:
		if len(b.Models) < 1 || len(b.Models) > 32 {
			return errors.New(`model_gateway = "key" requires models with 1 to 32 model names`)
		}
		b.Models = slices.Clone(b.Models)
		slices.Sort(b.Models)
		for i, model := range b.Models {
			if !namePattern.MatchString(model) {
				return errors.New("models: use names of 1 to 40 lowercase letters, digits or hyphens, beginning with a letter and ending with a letter or digit")
			}
			if i > 0 && b.Models[i-1] == model {
				return fmt.Errorf("models: %s is listed twice", model)
			}
		}
	default:
		return errors.New(`model_gateway: choose "url" or "key"`)
	}
	return nil
}

// UsesModelGateway reports whether a service needs the model gateway.
func UsesModelGateway(s Service) bool {
	for _, b := range s.Bindings {
		if b.ModelGateway != "" {
			return true
		}
	}
	return false
}
