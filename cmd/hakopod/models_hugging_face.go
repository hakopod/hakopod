package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hakopod/hakopod/internal/models"
)

var notInModelName = regexp.MustCompile(`[^a-z0-9]+`)

// hubModelName suggests a name for a model from its repository. It is empty
// when the repository's name leaves nothing usable.
func hubModelName(catalogID string) string {
	ref, err := models.ParseHubReference(catalogID)
	if err != nil {
		return ""
	}
	_, name, _ := strings.Cut(strings.ToLower(ref.Repository), "/")
	name = strings.TrimSuffix(notInModelName.ReplaceAllString(name, "-"), "-gguf")
	name = strings.TrimLeft(name, "-0123456789")
	return strings.TrimRight(name[:min(len(name), 40)], "-")
}

func statedLicense(license string) string {
	if license == "" {
		return "not stated"
	}
	return license
}

func hubAccess(gated string, private bool) string {
	switch {
	case private:
		return "private"
	case gated == "" || gated == "no":
		return "public"
	case gated == "manual":
		return "gated, the publisher approves each request"
	}
	return "gated, after accepting the publisher's terms"
}

func printHubSource(w io.Writer, s models.HuggingFace) {
	publisher, _, _ := strings.Cut(s.Repository, "/")
	fmt.Fprintf(w, "From Hugging Face\n  Publisher  %s\n  Commit     %s (%s)\n  License    %s\n  Access     %s\n", publisher, s.Commit, s.Revision, statedLicense(s.License), hubAccess(s.Gated, s.Private))
	for _, file := range s.Files {
		fmt.Fprintf(w, "  File       %s, %s\n             sha256 %s\n", file.Path, modelBytes(file.Bytes), file.SHA256)
	}
	fmt.Fprintln(w)
}

// hubHint says where a token goes when Hugging Face asks for one.
func hubHint(err error) error {
	var exit *exitError
	if !errors.As(err, &exit) {
		return err
	}
	for _, code := range []models.HubErrorCode{models.HubTokenRequired, models.HubTokenRefused} {
		if strings.HasPrefix(exit.Error(), string(code)+":") {
			return &exitError{exit.code, exit.Error() + "\nSave a token for this environment: hakopod model token set"}
		}
	}
	return err
}

func (m modelCLI) inspect(ctx context.Context, ref string) error {
	if _, err := models.ParseHubReference(ref); err != nil {
		return &exitError{2, err.Error()}
	}
	if _, err := m.scope(); err != nil {
		return err
	}
	query := url.Values{"project": {m.cfg.Project}, "environment": {m.cfg.Environment}, "model": {ref}}
	for name, value := range map[string]string{"revision": m.f.Revision, "commit": m.f.Commit} {
		if value != "" {
			query.Set(name, value)
		}
	}
	var v struct {
		Repository string        `json:"repository"`
		Publisher  string        `json:"publisher"`
		Revision   string        `json:"revision"`
		Commit     string        `json:"commit"`
		License    string        `json:"license"`
		Gated      string        `json:"gated"`
		Private    bool          `json:"private"`
		Unlisted   int           `json:"unlisted_files"`
		Available  bool          `json:"inventory_available"`
		Suggested  string        `json:"suggested_quant"`
		Entry      *catalogModel `json:"entry"`
		Problem    *struct {
			Message string `json:"message"`
		} `json:"problem"`
		Conversions []models.HubConversion `json:"conversions"`
	}
	if err := m.read(ctx, "GET", "/models/hugging-face?"+query.Encode(), nil, &v); err != nil || m.f.JSON {
		return hubHint(err)
	}
	fmt.Fprintf(m.out, "%s\n  Publisher  %s\n  Commit     %s (%s)\n  License    %s\n  Access     %s\n", v.Repository, v.Publisher, v.Commit, v.Revision, statedLicense(v.License), hubAccess(v.Gated, v.Private))
	if v.Problem != nil || v.Entry == nil {
		if v.Problem != nil {
			fmt.Fprintf(m.out, "\n%s\n", v.Problem.Message)
		}
		if len(v.Conversions) == 0 {
			return nil
		}
		fmt.Fprintln(m.out, "\nOther publishers converted this model to GGUF. Choose one you trust:")
		w := tabwriter.NewWriter(m.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "MODEL\tPUBLISHER\tDOWNLOADS\tACCESS")
		for _, c := range v.Conversions {
			access := "public"
			if c.Gated {
				access = "gated"
			}
			fmt.Fprintf(w, "%s%s\t%s\t%d\t%s\n", models.HuggingFacePrefix, c.Repository, c.Publisher, c.Downloads, access)
		}
		return w.Flush()
	}
	e := *v.Entry
	fmt.Fprintf(m.out, "  Model      %s, %s parameters, up to %d tokens of context\n\n", e.Kind, e.Parameters, e.ContextLength)
	w := tabwriter.NewWriter(m.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "QUANT\tDOWNLOAD\tMIN RAM\tFITS HERE")
	for _, q := range e.Quants {
		name := q.Name
		if name == v.Suggested {
			name += " *"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", name, modelBytes(q.DownloadBytes), modelBytes(q.MinimumRAM), fitsHere(q.Fit))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if v.Suggested != "" {
		fmt.Fprint(m.notes, "* suggested, and used when you give no --quant. ")
	} else {
		fmt.Fprintln(m.notes, "No version of this model is known to fit on a server here. A plan shows what is missing.")
	}
	fmt.Fprintf(m.notes, "Next: hakopod model plan %s --quant QUANT\n", e.ID)
	if v.Unlisted > 0 {
		fmt.Fprintf(m.notes, "%d more GGUF files are not listed, because they are not a model that can run alone.\n", v.Unlisted)
	}
	if !v.Available {
		fmt.Fprintln(m.notes, "Hakopod could not read the servers, so nothing was checked for fit. Check that Kubernetes is reachable, then try again.")
	}
	return nil
}

// token manages the environment's Hugging Face token. The value comes from a
// hidden prompt, redirected input or a file, never from an argument.
func (m modelCLI) token(ctx context.Context, action string) error {
	scope, err := m.scope()
	if err != nil {
		return err
	}
	path, where := "/models/hugging-face/token?"+scope, m.cfg.Project+"/"+m.cfg.Environment
	if action != "set" && (m.f.FromFile != "" || m.f.FromStdin) {
		return &exitError{2, "--stdin and --from-file are only for hakopod model token set"}
	}
	switch action {
	case "show":
		var state struct {
			Saved     bool       `json:"saved"`
			UpdatedAt *time.Time `json:"updated_at"`
		}
		if err := m.read(ctx, "GET", path, nil, &state); err != nil || m.f.JSON {
			return err
		}
		if !state.Saved || state.UpdatedAt == nil {
			fmt.Fprintf(m.out, "No Hugging Face token is saved for %s. Public models do not need one.\n", where)
			return nil
		}
		fmt.Fprintf(m.out, "A Hugging Face token is saved for %s since %s. Its value cannot be shown.\n", where, state.UpdatedAt.Format(time.RFC3339))
		return nil
	case "set":
		value, err := m.readToken()
		if err != nil {
			return err
		}
		if !models.ValidHubToken(value) {
			return &exitError{2, "this is not a whole Hugging Face token; tokens start with hf_ and are one word"}
		}
		var out struct {
			Saved     bool `json:"saved"`
			Confirmed bool `json:"confirmed"`
		}
		if err := m.c.request(ctx, "PUT", path, map[string]any{"token": value}, "", &out); err != nil {
			return err
		}
		if m.f.JSON {
			return m.json(out)
		}
		if !out.Confirmed {
			fmt.Fprintf(m.out, "The token is saved for %s, but Hugging Face could not confirm that it is valid. Look up a private or gated model to test it.\n", where)
			return nil
		}
		fmt.Fprintf(m.out, "Hugging Face accepted the token. It is saved for %s and used only when a model is not public.\n", where)
		return nil
	case "delete":
		var out struct {
			Deleted bool `json:"deleted"`
		}
		if err := m.read(ctx, "DELETE", path, nil, &out); err != nil || m.f.JSON {
			return err
		}
		if !out.Deleted {
			fmt.Fprintf(m.out, "No Hugging Face token was saved for %s.\n", where)
			return nil
		}
		fmt.Fprintf(m.out, "Token deleted from %s. Downloaded models keep running. To end its access everywhere, also revoke it on huggingface.co.\n", where)
		return nil
	}
	return &exitError{2, "usage: hakopod model token show | set [--stdin | --from-file FILE] | delete"}
}

func (m modelCLI) readToken() (string, error) {
	if m.f.FromFile != "" || m.f.FromStdin {
		value, err := readSecretValue(m.f.FromFile, m.f.FromStdin, modelInput)
		return strings.TrimSpace(value), err
	}
	if !approvalInteractive() {
		return "", &exitError{2, "give the token through --stdin or --from-file FILE; it is never accepted as an argument"}
	}
	fmt.Fprint(m.notes, "Hugging Face token with read access (hidden, from huggingface.co/settings/tokens): ")
	raw, err := readHidden()
	fmt.Fprintln(m.notes)
	return strings.TrimSpace(string(raw)), err
}
