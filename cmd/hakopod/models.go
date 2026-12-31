package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hakopod/hakopod/internal/models"
	"github.com/hakopod/hakopod/internal/spec"
	"github.com/hakopod/hakopod/internal/store"
	"golang.org/x/term"
)

const modelUsage = `usage: hakopod model catalog | list | show MODEL
       hakopod model plan|deploy CATALOG_ID [--name NAME] [--quant QUANT] [--context TOKENS] [--parallel-requests 1|2|4] [--accelerator auto|cpu|gpu] [--node SERVER]
       hakopod model inspect hf.co/OWNER/NAME [--model-revision BRANCH]   see what a Hugging Face model offers
       hakopod model plan|deploy hf.co/OWNER/NAME[:QUANT] [--model-revision BRANCH] [--model-commit COMMIT] [the options above]
       hakopod model token show | set [--stdin | --from-file FILE] | delete   the Hugging Face token of an environment
       hakopod model plan|deploy MODEL_ID [--context TOKENS] [--parallel-requests 1|2|4]   change a model, or start a stopped one
       hakopod model retry MODEL [--accept-digest DIGEST] [--wait]
       hakopod model delete MODEL --confirm NAME --weights keep|delete
       hakopod model connection-plan|connect|disconnect MODEL --application-id APP --service SERVICE
       hakopod model key create|list MODEL [--name NAME] | key delete MODEL KEY_ID
       hakopod model gateway show | gateway plan|deploy [--public on|off]`

type modelFlags struct {
	Quant, Accelerator, Node, Public, PlanDigest string
	Revision, Commit                             string
	Confirm, Weights, AcceptDigest               string
	URLVariable, KeyVariable, ModelVariable      string
	Context, ParallelRequests, RequestsPerMinute int64
	AcceptUnknownFit, Disconnect                 bool
	WaitTimeout                                  time.Duration
	Name, ApplicationID, Service, IdempotencyKey string // shared flags, set by run
	FromFile                                     string
	Wait, JSON, FromStdin                        bool
	names                                        []string
}

func addModelFlags(fs *flag.FlagSet) *modelFlags {
	f := &modelFlags{}
	own := func(name string) string { f.names = append(f.names, name); return name }
	fs.StringVar(&f.Quant, own("quant"), "", "model quantization; omit for the default")
	fs.StringVar(&f.Revision, own("model-revision"), "", "Hugging Face model: the branch or tag to use; omit for main")
	fs.StringVar(&f.Commit, own("model-commit"), "", "Hugging Face model: the exact commit of a reviewed plan")
	fs.Int64Var(&f.Context, own("context"), 0, "model context size in tokens; omit for the default")
	fs.Int64Var(&f.ParallelRequests, own("parallel-requests"), 0, "requests the model answers at once: 1, 2 or 4; omit to let the fit check choose, or to keep a deployed model's number")
	fs.StringVar(&f.Accelerator, own("accelerator"), "", "run the model on auto, cpu or gpu")
	fs.StringVar(&f.Node, own("node"), "", "server that runs the model; omit to let the fit check choose")
	fs.BoolVar(&f.AcceptUnknownFit, own("accept-unknown-fit"), false, "deploy a model although Hakopod cannot tell whether it fits")
	fs.StringVar(&f.PlanDigest, own("plan-digest"), "", "digest of the reviewed model plan; required without a terminal")
	fs.DurationVar(&f.WaitTimeout, own("wait-timeout"), time.Hour, "longest time model --wait follows a model")
	fs.StringVar(&f.Confirm, own("confirm"), "", "name of the model to delete, or of the application to connect or disconnect")
	fs.StringVar(&f.Weights, own("weights"), "", "model delete: keep or delete the downloaded weights")
	fs.StringVar(&f.AcceptDigest, own("accept-digest"), "", "model retry: approve this changed upstream digest")
	fs.StringVar(&f.URLVariable, own("url-variable"), "", "environment variable that receives the model endpoint (default OPENAI_BASE_URL, or the one the service already uses)")
	fs.StringVar(&f.KeyVariable, own("key-variable"), "", "environment variable that receives the application's model key (default OPENAI_API_KEY, or the one the service already uses)")
	fs.StringVar(&f.ModelVariable, own("model-variable"), "", "optional environment variable that receives the model name")
	fs.Int64Var(&f.RequestsPerMinute, own("requests-per-minute"), 0, "model key request limit; 0 means no limit")
	fs.StringVar(&f.Public, own("public"), "", "model gateway: turn the public endpoint on or off")
	fs.BoolVar(&f.Disconnect, own("disconnect"), false, "model connection-plan: review removing the connection")
	return f
}

// misused names a model flag given to another command, so it is never ignored.
func (f *modelFlags) misused(fs *flag.FlagSet) string {
	found := ""
	fs.Visit(func(v *flag.Flag) {
		if found == "" && slices.Contains(f.names, v.Name) {
			found = v.Name
		}
	})
	return found
}

// Swapped by tests.
var (
	modelPoll            = 3 * time.Second
	modelInput io.Reader = os.Stdin
	readHidden           = func() ([]byte, error) { return term.ReadPassword(int(os.Stdin.Fd())) }
)

var (
	modelIDPattern   = regexp.MustCompile(`^[a-f0-9]{32}$`)
	modelNamePattern = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)
)

type modelView struct {
	models.Model
	InternalURL string `json:"internal_url"`
	PublicURL   string `json:"public_url"`
}

// modelPlan holds the fields printed from a model, connection or gateway plan.
type modelPlan struct {
	Request         models.Request    `json:"request"`
	Selection       models.Selection  `json:"selection"`
	Fit             *models.FitResult `json:"fit"`
	ModelName       string            `json:"model_name"`
	ApplicationName string            `json:"application_name"`
	Public          bool              `json:"public"`
	Changes         []spec.Change     `json:"changes"`
	Warnings        []string          `json:"warnings"`
	Effects         []models.Effect   `json:"effects"`
	PlanDigest      string            `json:"plan_digest"`
}

type modelCatalog struct {
	GatewayStatus      string         `json:"gateway_status"`
	InventoryAvailable bool           `json:"inventory_available"`
	Items              []catalogModel `json:"items"`
}

type catalogModel struct {
	models.Entry
	Quants []struct {
		models.Quant
		Fit *models.FitResult `json:"fit"`
	} `json:"quants"`
}

// modelCLI carries one command's client, scope and output. Results go to out;
// progress, prompts and notes go to notes, so --json output stays parseable.
type modelCLI struct {
	c          *client
	cfg        config
	f          modelFlags
	out, notes io.Writer
}

func modelCommand(ctx context.Context, c *client, cfg config, args []string, f modelFlags, out, notes io.Writer) error {
	m := modelCLI{c, cfg, f, out, notes}
	usage := &exitError{2, modelUsage}
	if len(args) == 0 {
		return usage
	}
	action := args[0]
	if f.Wait && !slices.Contains([]string{"deploy", "retry", "connect", "disconnect"}, action) {
		return &exitError{2, "--wait applies only to model deploy, retry, connect and disconnect"}
	}
	switch {
	case action == "catalog" && len(args) == 1:
		return m.catalog(ctx)
	case action == "list" && len(args) == 1:
		return m.list(ctx)
	case action == "show" && len(args) == 2:
		return m.show(ctx, args[1])
	case action == "inspect" && len(args) == 2:
		return m.inspect(ctx, args[1])
	case action == "token" && len(args) == 2:
		return m.token(ctx, args[1])
	case (action == "plan" || action == "deploy") && len(args) == 2:
		return m.deploy(ctx, args[1], action == "deploy")
	case action == "retry" && len(args) == 2:
		return m.retry(ctx, args[1])
	case action == "delete" && len(args) == 2:
		return m.delete(ctx, args[1])
	case (action == "connection-plan" || action == "connect" || action == "disconnect") && len(args) == 2:
		return m.connect(ctx, args[1], action)
	case action == "key" && len(args) >= 3:
		return m.key(ctx, args[1:])
	case action == "gateway" && len(args) == 2:
		return m.gateway(ctx, args[1])
	}
	return usage
}

// read fetches one response, prints it as is with --json and decodes it.
func (m modelCLI) read(ctx context.Context, method, path string, body, into any) error {
	var raw json.RawMessage
	if err := m.c.request(ctx, method, path, body, "", &raw); err != nil {
		return err
	}
	if m.f.JSON {
		return m.json(raw)
	}
	return json.Unmarshal(raw, into)
}

func (m modelCLI) json(v any) error {
	e := json.NewEncoder(m.out)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

func (m modelCLI) scope() (string, error) {
	if m.cfg.Project == "" || m.cfg.Environment == "" {
		return "", &exitError{2, "project and environment are required; use --project/--environment or a saved login context"}
	}
	return url.Values{"project": {m.cfg.Project}, "environment": {m.cfg.Environment}}.Encode(), nil
}

// find accepts a model ID, or a model name in the current project and environment.
func (m modelCLI) find(ctx context.Context, ref string) (modelView, error) {
	var found modelView
	if modelIDPattern.MatchString(ref) {
		err := m.c.request(ctx, "GET", "/models/"+ref, nil, "", &found)
		return found, err
	}
	scope, err := m.scope()
	if err != nil {
		return found, err
	}
	var list struct {
		Items []modelView `json:"items"`
	}
	if err := m.c.request(ctx, "GET", "/models?"+scope, nil, "", &list); err != nil {
		return found, err
	}
	for _, item := range list.Items {
		if item.Name == ref {
			return item, nil
		}
	}
	return found, &exitError{2, fmt.Sprintf("model %q not found in %s/%s; run hakopod model list", ref, m.cfg.Project, m.cfg.Environment)}
}

func (m modelCLI) catalog(ctx context.Context) error {
	var c modelCatalog
	if err := m.read(ctx, "GET", "/models/catalog", nil, &c); err != nil || m.f.JSON {
		return err
	}
	w := tabwriter.NewWriter(m.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "CATALOG ID\tKIND\tSIZE\tQUANT\tDOWNLOAD\tMIN RAM\tCONTEXT\tFITS HERE\tLICENSE")
	for _, e := range c.Items {
		for _, q := range e.Quants {
			quant := q.Name
			if q.Name == e.DefaultQuant {
				quant += " *"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n", e.ID, e.Kind, e.Parameters, quant, modelBytes(q.DownloadBytes), modelBytes(q.MinimumRAM), e.DefaultContext, fitsHere(q.Fit), e.License)
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(m.notes, "* default quant. CONTEXT is the default context size. Check one before deploying: hakopod model plan CATALOG_ID")
	if !c.InventoryAvailable {
		fmt.Fprintln(m.notes, "Hakopod could not read the servers, so nothing was checked for fit. Check that Kubernetes is reachable, then try again.")
	}
	return nil
}

func fitsHere(fit *models.FitResult) string {
	switch {
	case fit == nil:
		return "not checked"
	case fit.Verdict == models.Fits:
		return "yes, " + strings.ToUpper(fit.Accelerator)
	case fit.Verdict == models.DoesNotFit:
		return "no"
	}
	return "unknown"
}

func (m modelCLI) list(ctx context.Context) error {
	scope, err := m.scope()
	if err != nil {
		return err
	}
	var list struct {
		Items []modelView `json:"items"`
	}
	if err := m.read(ctx, "GET", "/models?"+scope, nil, &list); err != nil || m.f.JSON {
		return err
	}
	if len(list.Items) == 0 {
		fmt.Fprintf(m.out, "No models in %s/%s. See what you can run: hakopod model catalog\n", m.cfg.Project, m.cfg.Environment)
		return nil
	}
	w := tabwriter.NewWriter(m.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tNAME\tCATALOG ID\tQUANT\tRUNS ON\tSTATUS")
	for _, v := range list.Items {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", v.ID, v.Name, v.Selection.CatalogID, v.Selection.Quant, runsOn(v.Selection.Accelerator, v.Selection.Node), modelState(v))
	}
	return w.Flush()
}

func (m modelCLI) show(ctx context.Context, ref string) error {
	v, err := m.find(ctx, ref)
	if err != nil {
		return err
	}
	if m.f.JSON {
		var raw json.RawMessage
		if err := m.c.request(ctx, "GET", "/models/"+v.ID, nil, "", &raw); err != nil {
			return err
		}
		return m.json(raw)
	}
	s := v.Selection
	fmt.Fprintf(m.out, "%s  %s/%s  %s\n", v.Name, v.Project, v.Environment, modelState(v))
	fmt.Fprintf(m.out, "  ID           %s\n  Catalog      %s, %s, %d tokens of context, %s\n  Runs on      %s, %s of memory reserved\n  Application  %s\n", v.ID, s.CatalogID, s.Quant, s.Context, atOnce(s), runsOn(s.Accelerator, s.Node), modelBytes(s.MemoryMiB<<20), v.Application)
	if s.HuggingFace != nil {
		fmt.Fprintf(m.out, "  Commit       %s\n  License      %s\n", s.HuggingFace.Commit, statedLicense(s.HuggingFace.License))
	}
	printModelProblem(m.out, v)
	if v.Status == models.StatusStopped {
		fmt.Fprintf(m.out, "\nThe model is stopped and its weights are on the disk. Start it: hakopod model deploy %s\n", v.ID)
		return nil
	}
	path, body := "chat/completions", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"Hello"}]}`, v.Name)
	if s.Kind == "embedding" {
		path, body = "embeddings", fmt.Sprintf(`{"model":%q,"input":"Hello"}`, v.Name)
	}
	fmt.Fprintf(m.out, `
Any OpenAI client works. Send the model name %q.

From an application on this installation, the private address is
  %s
It answers only connected applications. Connecting one also gives it its own key:
  hakopod model connection-plan %s --application-id APP --service SERVICE

`, v.Name, v.InternalURL, v.Name)
	if v.PublicURL == "" {
		fmt.Fprint(m.out, `From anywhere else: the public endpoint is off. An administrator can review turning it on:
  hakopod model gateway plan --public on

Example, run inside a connected application:
`)
	} else {
		fmt.Fprintf(m.out, `From anywhere else, use the public endpoint with an access key:
  hakopod model key create %s --name laptop
  export OPENAI_BASE_URL=%s
  export OPENAI_API_KEY=...

Example:
`, v.Name, v.PublicURL)
	}
	fmt.Fprintf(m.out, `  curl "$OPENAI_BASE_URL/%s" -H "Authorization: Bearer $OPENAI_API_KEY" \
    -H "Content-Type: application/json" -d '%s'
`, path, body)
	return nil
}

// request builds a new model's request. The quant and name default from the catalog.
func (m modelCLI) request(ctx context.Context, catalogID string) (models.Request, error) {
	r := models.Request{Project: m.cfg.Project, Environment: m.cfg.Environment, Name: m.f.Name, CatalogID: catalogID, Quant: m.f.Quant, Context: m.f.Context, ParallelRequests: m.f.ParallelRequests, Accelerator: m.f.Accelerator, Node: m.f.Node}
	if _, err := m.scope(); err != nil {
		return r, err
	}
	if r.Accelerator == "" {
		r.Accelerator = models.AcceleratorAuto
	}
	if !slices.Contains([]string{models.AcceleratorAuto, models.AcceleratorCPU, models.AcceleratorGPU}, r.Accelerator) {
		return r, &exitError{2, "--accelerator must be auto, cpu or gpu"}
	}
	hub := strings.Contains(catalogID, "/")
	if !hub && (m.f.Revision != "" || m.f.Commit != "") {
		return r, &exitError{2, "--model-revision and --model-commit are only for a model from Hugging Face, such as hf.co/OWNER/NAME"}
	}
	if hub {
		r.Revision, r.Commit = m.f.Revision, m.f.Commit
	}
	if r.Name == "" && hub {
		if r.Name = hubModelName(catalogID); r.Name == "" {
			return r, &exitError{2, "give the model a name with --name; clients send it"}
		}
	}
	if r.Name == "" {
		r.Name = strings.ReplaceAll(catalogID, ".", "-")
	}
	if !modelNamePattern.MatchString(r.Name) {
		return r, &exitError{2, "--name must start with a lowercase letter and use at most 40 lowercase letters, digits and hyphens"}
	}
	if r.Quant != "" || hub {
		return r, nil // Hakopod chooses the version of a Hugging Face model
	}
	var c modelCatalog
	if err := m.c.request(ctx, "GET", "/models/catalog", nil, "", &c); err != nil {
		return r, err
	}
	for _, e := range c.Items {
		if e.ID == catalogID {
			r.Quant = e.DefaultQuant
			return r, nil
		}
	}
	return r, &exitError{2, fmt.Sprintf("%q is not in the model catalog; run hakopod model catalog", catalogID)}
}

func (m modelCLI) deploy(ctx context.Context, ref string, deploy bool) error {
	planPath, deployPath := "/models/plan", "/models"
	var in any
	body := map[string]any{}
	command := "hakopod model deploy " + ref
	if modelIDPattern.MatchString(ref) {
		if m.f.Quant != "" || m.f.Accelerator != "" || m.f.Node != "" || m.f.Name != "" {
			return &exitError{2, "only --context and --parallel-requests can change on an existing model; to use another quant, accelerator or server, deploy a second model and delete this one"}
		}
		change := map[string]any{}
		if m.f.Context != 0 {
			change["context"], body["context"] = m.f.Context, m.f.Context
			command += fmt.Sprintf(" --context %d", m.f.Context)
		}
		if m.f.ParallelRequests != 0 {
			change["parallel_requests"], body["parallel_requests"] = m.f.ParallelRequests, m.f.ParallelRequests
			command += fmt.Sprintf(" --parallel-requests %d", m.f.ParallelRequests)
		}
		planPath, deployPath, in = "/models/"+ref+"/plan", "/models/"+ref+"/deploy", change
	} else {
		r, err := m.request(ctx, ref)
		if err != nil {
			return err
		}
		in, body["request"] = r, r
		command = deployCommand(r)
	}
	if !deploy || m.f.PlanDigest == "" {
		plan, err := m.review(ctx, planPath, in, !deploy)
		if err != nil {
			return hubHint(err)
		}
		if plan.Selection.HuggingFace != nil && body["request"] != nil {
			// The plan names the exact commit and version that were reviewed.
			body["request"], command = plan.Request, deployCommand(plan.Request)
		}
		if plan.Fit != nil && plan.Fit.Verdict == models.DoesNotFit {
			return &exitError{4, "model_does_not_fit: " + fitProblem(*plan.Fit) + " Nothing was created."}
		}
		// The number depends on free memory, so deploy names the one that was reviewed.
		if r, ok := body["request"].(models.Request); ok && r.ParallelRequests == 0 && plan.Selection.ParallelRequests != 0 {
			r.ParallelRequests = plan.Selection.ParallelRequests
			body["request"] = r
			command += fmt.Sprintf(" --parallel-requests %d", r.ParallelRequests)
		}
		unknown := plan.Fit != nil && plan.Fit.Verdict == models.UnknownFit
		if unknown {
			command += " --accept-unknown-fit"
		}
		if !deploy {
			if !m.f.JSON {
				fmt.Fprintf(m.out, "\nDeploy exactly this plan:\n  %s --plan-digest %s --wait\n", command, plan.PlanDigest)
			}
			return nil
		}
		if unknown && !m.f.AcceptUnknownFit {
			return &exitError{2, "Hakopod cannot tell whether this model fits. Read the reasons above, then add --accept-unknown-fit to deploy it anyway. Nothing was created."}
		}
		if err := m.confirm("Deploy this model?", command, plan.PlanDigest); err != nil {
			return err
		}
		m.f.PlanDigest = plan.PlanDigest
	}
	body["plan_digest"] = m.f.PlanDigest
	if m.f.AcceptUnknownFit {
		body["acknowledge_unknown_fit"] = true
	}
	return m.submit(ctx, deployPath, body)
}

func deployCommand(r models.Request) string {
	command := "hakopod model deploy " + r.CatalogID + " --name " + r.Name
	for _, option := range [][2]string{{"--quant", r.Quant}, {"--accelerator", r.Accelerator}, {"--model-revision", r.Revision}, {"--model-commit", r.Commit}} {
		if option[1] != "" {
			command += " " + option[0] + " " + option[1]
		}
	}
	if r.Context != 0 {
		command += fmt.Sprintf(" --context %d", r.Context)
	}
	if r.ParallelRequests != 0 {
		command += fmt.Sprintf(" --parallel-requests %d", r.ParallelRequests)
	}
	if r.Node != "" {
		command += " --node " + r.Node
	}
	return command + " --project " + r.Project + " --environment " + r.Environment
}

// submit sends a model change and, with --wait, follows it to the end.
func (m modelCLI) submit(ctx context.Context, path string, body any) error {
	var v modelView
	if err := m.c.request(ctx, "POST", path, body, m.idempotencyKey(), &v); err != nil {
		return err
	}
	if m.f.Wait {
		var err error
		if v, err = m.wait(ctx, v); err != nil {
			return err
		}
	}
	if m.f.JSON {
		return m.json(v)
	}
	fmt.Fprintf(m.out, "%s  %s  %s\n", v.ID, v.Name, modelState(v))
	if !m.f.Wait {
		fmt.Fprintf(m.out, "Hakopod carries on in the background. Follow it: hakopod model show %s\n", v.ID)
	} else {
		fmt.Fprintf(m.out, "See how to call it: hakopod model show %s\n", v.ID)
	}
	return nil
}

func (m modelCLI) idempotencyKey() string {
	if m.f.IdempotencyKey != "" {
		return m.f.IdempotencyKey
	}
	return store.NewID()
}

// review requests a plan and prints it: as the command's result when the
// command only plans, otherwise as a note before the confirmation.
func (m modelCLI) review(ctx context.Context, path string, in any, result bool) (modelPlan, error) {
	var raw json.RawMessage
	var plan modelPlan
	if err := m.c.request(ctx, "POST", path, in, "", &raw); err != nil {
		return plan, err
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		return plan, err
	}
	if result && m.f.JSON {
		return plan, m.json(raw)
	}
	w := m.notes
	if result {
		w = m.out
	}
	printModelPlan(w, plan)
	return plan, nil
}

// confirm asks on a terminal. Anywhere else the reviewed plan digest is required.
func (m modelCLI) confirm(question, command, digest string) error {
	if m.f.JSON || !approvalInteractive() {
		return &exitError{2, "Nothing was changed. Review the plan above, then run: " + command + " --plan-digest " + digest}
	}
	fmt.Fprintf(m.notes, "\n%s [y/N]: ", question)
	answer, err := bufio.NewReader(modelInput).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
		return &exitError{2, "Cancelled. Nothing was changed."}
	}
	return nil
}

// wait follows a model until it is ready, fails or the time runs out. Hakopod
// keeps working on the server either way.
func (m modelCLI) wait(ctx context.Context, v modelView) (modelView, error) {
	if m.f.WaitTimeout <= 0 {
		return v, &exitError{2, "--wait-timeout must be positive"}
	}
	deadline := time.NewTimer(m.f.WaitTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(modelPoll)
	defer tick.Stop()
	last, failures := "", 0
	for {
		// Report a download every five percent rather than on every poll.
		step := string(v.Status) + v.Message
		if v.Progress.TotalBytes > 0 && v.Status == models.StatusDownloading {
			step += fmt.Sprint(v.Progress.CompletedBytes * 20 / v.Progress.TotalBytes)
		}
		if step != last {
			line := modelState(v)
			if v.Message != "" && v.Status != models.StatusError {
				line += ". " + v.Message
			}
			fmt.Fprintln(m.notes, line)
			last = step
		}
		switch v.Status {
		case models.StatusReady:
			return v, nil
		case models.StatusError:
			printModelProblem(m.notes, v)
			return v, &exitError{5, fmt.Sprintf("model %s did not become ready: %s", v.Name, v.ErrorCode)}
		case models.StatusStopping, models.StatusStopped, models.StatusDeleting, models.StatusDeleted:
			return v, &exitError{5, fmt.Sprintf("model %s is %s; someone stopped or deleted it", v.Name, v.Status)}
		}
		select {
		case <-ctx.Done():
			return v, errors.New("stopped waiting; Hakopod carries on with the model on the server")
		case <-deadline.C:
			if v.ErrorCode != "" {
				printModelProblem(m.notes, v)
			}
			return v, fmt.Errorf("stopped waiting after %s while the model was %s; Hakopod carries on with it on the server. Check it with: hakopod model show %s", m.f.WaitTimeout, v.Status, v.ID)
		case <-tick.C:
		}
		var next modelView
		err := m.c.request(ctx, "GET", "/models/"+v.ID, nil, "", &next)
		if err == nil {
			v, failures = next, 0
			continue
		}
		// A long download outlives a short interruption, but not a refusal.
		if failures++; exitCode(err) != 1 || failures == 5 {
			return v, err
		}
	}
}

func (m modelCLI) retry(ctx context.Context, ref string) error {
	v, err := m.find(ctx, ref)
	if err != nil {
		return err
	}
	body := map[string]any{}
	if m.f.AcceptDigest != "" {
		body["accept_digest"] = m.f.AcceptDigest
	}
	return m.submit(ctx, "/models/"+v.ID+"/retry", body)
}

func (m modelCLI) delete(ctx context.Context, ref string) error {
	if m.f.Weights != "keep" && m.f.Weights != "delete" {
		return &exitError{2, "delete requires --weights keep (free the memory, keep the download) or --weights delete (also delete the download)"}
	}
	if m.f.Confirm == "" {
		return &exitError{2, "delete requires --confirm with the model's name"}
	}
	v, err := m.find(ctx, ref)
	if err != nil {
		return err
	}
	if m.f.Confirm != v.Name {
		return &exitError{2, fmt.Sprintf("--confirm must be the model's name, %q; nothing was deleted", v.Name)}
	}
	var out modelView
	if err := m.c.request(ctx, "DELETE", "/models/"+v.ID, map[string]any{"confirm_name": m.f.Confirm, "weights": m.f.Weights}, m.idempotencyKey(), &out); err != nil {
		return err
	}
	if m.f.JSON {
		return m.json(out)
	}
	fmt.Fprintf(m.out, "%s  %s  %s\n", out.ID, out.Name, out.Status)
	if m.f.Weights == "keep" {
		fmt.Fprintf(m.out, "The weights stay on the disk. Start the model again: hakopod model deploy %s\n", out.ID)
	}
	return nil
}

func (m modelCLI) connect(ctx context.Context, ref, action string) error {
	if m.f.ApplicationID == "" || m.f.Service == "" {
		return &exitError{2, action + " requires --application-id and --service"}
	}
	if m.f.Disconnect && action == "connect" {
		return &exitError{2, "use hakopod model disconnect to remove a connection"}
	}
	if action != "connection-plan" && m.f.PlanDigest != "" && m.f.Confirm == "" {
		return &exitError{2, "--plan-digest also requires --confirm with the name of the reviewed application"}
	}
	v, err := m.find(ctx, ref)
	if err != nil {
		return err
	}
	application := m.f.ApplicationID
	if !modelIDPattern.MatchString(application) {
		if _, err := m.scope(); err != nil {
			return err
		}
		app, err := findApp(ctx, m.c, m.cfg, application, "")
		if err != nil {
			return err
		}
		application = app.ID
	}
	disconnect := m.f.Disconnect || action == "disconnect"
	verb := "connect"
	connection := map[string]any{"application_id": application, "service": m.f.Service}
	if disconnect {
		verb = "disconnect"
		connection["disconnect"] = true
	}
	variables := ""
	for _, variable := range [][3]string{{"url_variable", "--url-variable", m.f.URLVariable}, {"key_variable", "--key-variable", m.f.KeyVariable}, {"model_variable", "--model-variable", m.f.ModelVariable}} {
		if variable[2] != "" {
			connection[variable[0]] = variable[2]
			variables += " " + variable[1] + " " + variable[2]
		}
	}
	if action == "connection-plan" || m.f.PlanDigest == "" {
		plan, err := m.review(ctx, "/models/"+v.ID+"/connection-plan", connection, action == "connection-plan")
		if err != nil {
			return err
		}
		command := fmt.Sprintf("hakopod model %s %s --application-id %s --service %s", verb, v.ID, application, m.f.Service)
		command += variables + " --confirm " + plan.ApplicationName
		if action == "connection-plan" {
			if !m.f.JSON {
				fmt.Fprintf(m.out, "\nDeploy exactly this plan:\n  %s --plan-digest %s --wait\n", command, plan.PlanDigest)
			}
			return nil
		}
		if m.f.Confirm != "" && m.f.Confirm != plan.ApplicationName {
			return &exitError{2, fmt.Sprintf("--confirm must be the application's name, %q; nothing was changed", plan.ApplicationName)}
		}
		if err := m.confirm("Deploy this change to "+plan.ApplicationName+"?", command, plan.PlanDigest); err != nil {
			return err
		}
		m.f.PlanDigest, m.f.Confirm = plan.PlanDigest, plan.ApplicationName
	}
	var d store.Deployment
	if err := m.c.request(ctx, "POST", "/models/"+v.ID+"/connect", map[string]any{"connection": connection, "plan_digest": m.f.PlanDigest, "confirm_application": m.f.Confirm}, m.idempotencyKey(), &d); err != nil {
		return err
	}
	if m.f.Wait {
		if d, err = waitDeployment(ctx, m.c, d); err != nil {
			return err
		}
	}
	return deploymentOutput(d, m.f.JSON)
}

func (m modelCLI) key(ctx context.Context, args []string) error {
	action := args[0]
	if len(args) != 2 && !(action == "delete" && len(args) == 3) || !slices.Contains([]string{"create", "list", "delete"}, action) {
		return &exitError{2, "usage: hakopod model key create MODEL --name NAME [--requests-per-minute N] | key list MODEL | key delete MODEL KEY_ID"}
	}
	if action == "create" {
		if len(m.f.Name) < 1 || len(m.f.Name) > 64 {
			return &exitError{2, "key create requires --name with at most 64 characters"}
		}
		if m.f.RequestsPerMinute < 0 || m.f.RequestsPerMinute > 100000 {
			return &exitError{2, "--requests-per-minute must be 0 to 100000; 0 means no limit"}
		}
	}
	if action == "delete" && len(args) != 3 {
		return &exitError{2, "key delete requires the model and the key ID from hakopod model key list"}
	}
	v, err := m.find(ctx, args[1])
	if err != nil {
		return err
	}
	path := "/models/" + v.ID + "/keys"
	switch action {
	case "create":
		var created struct {
			Key   models.Key `json:"key"`
			Value string     `json:"value"`
		}
		if err := m.c.request(ctx, "POST", path, map[string]any{"name": m.f.Name, "requests_per_minute": m.f.RequestsPerMinute}, "", &created); err != nil {
			var exit *exitError
			if errors.As(err, &exit) && exit.code == 3 {
				return &exitError{3, exit.Error() + ". Creating a model key needs a credential with agent:credentials: create the key on the model's page in the dashboard, or sign in with hakopod login --project PROJECT --environment ENVIRONMENT --allow-credentials"}
			}
			return err
		}
		fmt.Fprintf(m.notes, "Key %q (%s) for %s. This is the only time the key is shown; store it now. It works once the gateway has applied it, usually within a minute.\n", created.Key.Name, created.Key.ID, strings.Join(created.Key.Models, ", "))
		if m.f.JSON {
			return m.json(created)
		}
		_, err := fmt.Fprintln(m.out, created.Value)
		return err
	case "list":
		var list struct {
			Items []models.Key `json:"items"`
		}
		if err := m.read(ctx, "GET", path, nil, &list); err != nil || m.f.JSON {
			return err
		}
		w := tabwriter.NewWriter(m.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tUSED BY\tREQUESTS PER MINUTE\tCREATED")
		for _, k := range list.Items {
			usedBy, limit := "people", "no limit"
			if k.Kind == "application" {
				usedBy = "application " + k.ApplicationID
			}
			if k.RequestsPerMinute > 0 {
				limit = fmt.Sprint(k.RequestsPerMinute)
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", k.ID, k.Name, usedBy, limit, k.CreatedAt.Format(time.RFC3339))
		}
		return w.Flush()
	}
	var out json.RawMessage
	if err := m.c.request(ctx, "DELETE", path+"/"+url.PathEscape(args[2]), nil, "", &out); err != nil {
		return err
	}
	if m.f.JSON {
		return m.json(out)
	}
	fmt.Fprintln(m.out, "Key deleted. The gateway refuses it once its next revision is applied.")
	return nil
}

func (m modelCLI) gateway(ctx context.Context, action string) error {
	var g struct {
		models.Gateway
		Version     string `json:"version"`
		Hostname    string `json:"hostname"`
		InternalURL string `json:"internal_url"`
		PublicURL   string `json:"public_url"`
	}
	if action == "show" {
		if err := m.read(ctx, "GET", "/model-gateway", nil, &g); err != nil || m.f.JSON {
			return err
		}
		fmt.Fprintf(m.out, "Model gateway  %s\n", g.Status)
		if g.Message != "" {
			fmt.Fprintf(m.out, "  %s\n", g.Message)
		}
		if g.Status == "absent" {
			fmt.Fprintln(m.out, "  Hakopod creates it with the first model.")
			return nil
		}
		public := "off"
		if g.Public {
			public = g.PublicURL
		}
		fmt.Fprintf(m.out, "  Version          %s\n  Internal URL     %s\n  Public endpoint  %s\n", g.Version, g.InternalURL, public)
		return nil
	}
	if action != "plan" && action != "deploy" {
		return &exitError{2, "usage: hakopod model gateway show | gateway plan|deploy [--public on|off]"}
	}
	public := m.f.Public == "on"
	if m.f.Public == "" {
		// Without --public the plan only updates the gateway version.
		if err := m.c.request(ctx, "GET", "/model-gateway", nil, "", &g); err != nil {
			return err
		}
		public = g.Public
	} else if m.f.Public != "on" && m.f.Public != "off" {
		return &exitError{2, "--public must be on or off"}
	}
	state := map[bool]string{true: "on", false: "off"}[public]
	if action == "plan" || m.f.PlanDigest == "" {
		plan, err := m.review(ctx, "/model-gateway/plan", map[string]any{"public": public}, action == "plan")
		if err != nil {
			return err
		}
		command := "hakopod model gateway deploy --public " + state
		if action == "plan" {
			if !m.f.JSON {
				fmt.Fprintf(m.out, "\nDeploy exactly this plan:\n  %s --plan-digest %s\n", command, plan.PlanDigest)
			}
			return nil
		}
		if err := m.confirm("Deploy the gateway with the public endpoint "+state+"?", command, plan.PlanDigest); err != nil {
			return err
		}
		m.f.PlanDigest = plan.PlanDigest
	}
	if err := m.c.request(ctx, "POST", "/model-gateway/deploy", map[string]any{"public": public, "plan_digest": m.f.PlanDigest}, m.idempotencyKey(), &g); err != nil {
		return err
	}
	if m.f.JSON {
		return m.json(g)
	}
	fmt.Fprintf(m.out, "Model gateway  %s, public endpoint %s. Follow it: hakopod model gateway show\n", g.Status, state)
	return nil
}

func atOnce(s models.Selection) string {
	if s.Parallel() == 1 {
		return "one request at a time"
	}
	return fmt.Sprintf("%d requests at once", s.Parallel())
}

func printModelPlan(w io.Writer, p modelPlan) {
	switch {
	case p.Fit != nil:
		s := p.Selection
		fmt.Fprintf(w, "%s: %s, %s, %d tokens of context, %s\n\n", p.Request.Name, s.CatalogID, s.Quant, s.Context, atOnce(s))
		if s.HuggingFace != nil {
			printHubSource(w, *s.HuggingFace)
		}
		printModelFit(w, *p.Fit)
	case p.ApplicationName != "":
		fmt.Fprintf(w, "%s and %s\n", p.ApplicationName, p.ModelName)
	default:
		fmt.Fprintf(w, "Model gateway, public endpoint %s\n", map[bool]string{true: "on", false: "off"}[p.Public])
	}
	if len(p.Effects) > 0 {
		fmt.Fprintln(w, "\nWhat will happen")
		for _, e := range p.Effects {
			fmt.Fprintf(w, "  %-7s %-12s %s", e.Action, e.Kind, e.Name)
			if e.Detail != "" {
				fmt.Fprintf(w, ": %s", e.Detail)
			}
			fmt.Fprintln(w)
		}
	}
	if len(p.Changes) > 0 {
		fmt.Fprintln(w, "\nConfiguration changes")
		for _, c := range p.Changes {
			field := strings.TrimSpace(c.Service + " " + c.Field)
			if c.Sensitive {
				fmt.Fprintf(w, "  %s: changed\n", field)
				continue
			}
			fmt.Fprintf(w, "  %s: %s -> %s\n", field, planValue(c.Before), planValue(c.After))
		}
	}
	warnings := p.Warnings
	if p.Fit != nil {
		for _, text := range p.Fit.Warnings {
			if !slices.Contains(warnings, text) {
				warnings = append(slices.Clip(warnings), text)
			}
		}
	}
	if len(warnings) > 0 {
		fmt.Fprintln(w, "\nWarnings")
		for _, text := range warnings {
			fmt.Fprintf(w, "  %s\n", text)
		}
	}
}

func printModelFit(w io.Writer, f models.FitResult) {
	where := ""
	if f.Node != "" {
		where = " on " + f.Node
	}
	verdict := map[string]string{models.Fits: "fits", models.DoesNotFit: "does not fit"}[f.Verdict]
	if verdict == "" {
		verdict = "unknown"
	}
	fmt.Fprintf(w, "Fit: %s%s (%s)\n", verdict, where, strings.ToUpper(f.Accelerator))
	free := func(bytes int64) string {
		if f.CapacityHidden {
			return "only administrators see what is free"
		}
		return modelBytes(bytes) + " available"
	}
	fmt.Fprintf(w, "  Memory  needs %s, %s\n", modelBytes(f.RequiredMemory), free(f.AvailableMemory))
	if f.Accelerator == models.AcceleratorGPU {
		gpu := ""
		if f.GPUProduct != "" {
			gpu = " on " + f.GPUProduct
		}
		available := f.AvailableVRAM
		if available == 0 && f.Verdict == models.UnknownFit {
			available = -1 // the labels that report VRAM are missing
		}
		fmt.Fprintf(w, "  VRAM    needs %s, %s%s\n", modelBytes(f.RequiredVRAM), free(available), gpu)
	}
	fmt.Fprintf(w, "  Disk    needs %s, %s", modelBytes(f.RequiredDisk), free(f.AvailableDisk))
	if f.WeightsCached {
		fmt.Fprint(w, "; the weights are already on the disk")
	}
	fmt.Fprintln(w)
	speed := f.Performance.Note
	if f.Performance.High > 0 {
		speed = strings.TrimSpace(fmt.Sprintf("%d to %d tokens per second (estimate). %s", f.Performance.Low, f.Performance.High, speed))
	} else if speed == "" {
		speed = "no estimate"
	}
	fmt.Fprintf(w, "  Speed   %s\n", speed)
	for _, reason := range f.Reasons {
		fmt.Fprintf(w, "  %s\n", reason)
	}
	if f.Suggestion != nil {
		fmt.Fprintf(w, "  Suggestion: %s\n", f.Suggestion.Message)
	}
}

func fitProblem(f models.FitResult) string {
	text := strings.Join(f.Reasons, " ")
	if f.Suggestion != nil {
		text += " " + f.Suggestion.Message
	}
	return strings.TrimSpace(text)
}

func printModelProblem(w io.Writer, v modelView) {
	if v.Message != "" {
		fmt.Fprintf(w, "  Cause        %s\n", v.Message)
	}
	if v.NextStep != "" {
		fmt.Fprintf(w, "  Next step    %s\n", v.NextStep)
	}
}

func modelState(v modelView) string {
	state := string(v.Status)
	if v.Status == models.StatusDownloading && v.Progress.TotalBytes > 0 {
		state += fmt.Sprintf(" %s of %s (%d%%)", modelBytes(v.Progress.CompletedBytes), modelBytes(v.Progress.TotalBytes), v.Progress.CompletedBytes*100/v.Progress.TotalBytes)
	}
	if v.Status == models.StatusError && v.ErrorCode != "" {
		state += " (" + string(v.ErrorCode) + ")"
	}
	return state
}

func runsOn(accelerator, node string) string {
	if node == "" {
		return strings.ToUpper(accelerator)
	}
	return node + " (" + strings.ToUpper(accelerator) + ")"
}

// planValue keeps a changed value on one short line.
func planValue(v any) string {
	if v == nil {
		return "(none)"
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		return "(unreadable)"
	}
	if text := []rune(string(encoded)); len(text) > 120 {
		return string(text[:117]) + "..."
	}
	return string(encoded)
}

func modelBytes(n int64) string {
	switch {
	case n < 0:
		return "unknown"
	case n < 1<<30:
		return fmt.Sprintf("%d MiB", n>>20)
	}
	return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
}
