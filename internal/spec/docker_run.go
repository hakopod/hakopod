package spec

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/api/resource"
)

const MaxDockerRunBytes = 32 << 10

// DockerRun is a docker run command rewritten as input for the Compose
// importer. Variable values are only in EnvFiles, never in YAML or Notes.
type DockerRun struct {
	YAML     []byte
	EnvFiles map[string]string
	Notes    []string
}

// ImportDockerRun converts one pasted docker run command through the Compose
// importer. No shell or container engine runs and no variable is expanded.
func ImportDockerRun(command, name string, variables map[string]string, base *Application, files map[string]string, bind func(string, string) string) (ComposeImport, error) {
	run, err := ParseDockerRun(command, files)
	if err != nil {
		return ComposeImport{}, err
	}
	result, err := ImportComposeWithEnvironmentFiles(run.YAML, name, variables, base, run.EnvFiles, bind)
	if err != nil {
		return ComposeImport{}, err
	}
	result.Warnings = append(run.Notes, result.Warnings...)
	return result, nil
}

// ParseDockerRun reads a command as literal text. Errors name options, variables
// and line numbers, but never repeat a value: it may be a password.
func ParseDockerRun(command string, files map[string]string) (DockerRun, error) {
	if len(command) > MaxDockerRunBytes {
		return DockerRun{}, errors.New("docker run: use a command of at most 32 KiB")
	}
	if !utf8.ValidString(command) || strings.ContainsRune(command, 0) {
		return DockerRun{}, errors.New("docker run: use UTF-8 text without NUL characters")
	}
	commands, err := splitDockerCommands(command)
	if err != nil {
		return DockerRun{}, err
	}
	var args []string
	var notes []string
	found := false
	for _, c := range commands {
		words := c.words
		if words[0] == "$" {
			words = words[1:]
		}
		if len(words) > 0 && words[0] == "sudo" {
			words = words[1:]
		}
		if len(words) == 0 {
			continue
		}
		if words[0] == "docker" || words[0] == "podman" {
			rest := words[1:]
			switch {
			case len(rest) > 1 && rest[0] == "container" && rest[1] == "run":
				rest = rest[1:]
				fallthrough
			case len(rest) > 0 && rest[0] == "run":
				if found {
					return DockerRun{}, fmt.Errorf("line %d: there is more than one docker run command; import them one at a time", c.line)
				}
				found, args = true, rest[1:]
				continue
			case len(rest) > 0 && rest[0] == "pull":
				notes = append(notes, "docker pull was ignored; Hakopod pulls the image when you deploy.")
				continue
			case len(rest) > 1 && rest[1] == "create" && rest[0] == "volume":
				notes = append(notes, "docker volume create was ignored; Hakopod creates the volumes that the service mounts.")
				continue
			case len(rest) > 1 && rest[1] == "create" && rest[0] == "network":
				notes = append(notes, "docker network create was ignored; services in one application already share a private network.")
				continue
			}
		}
		// The word itself could be part of a badly quoted secret.
		return DockerRun{}, fmt.Errorf("line %d: only a docker run command can be imported; remove the other commands, or quote a value that contains spaces, ; or &", c.line)
	}
	if !found {
		return DockerRun{}, errors.New("docker run: paste a command that starts with docker run")
	}
	r := &dockerRunReader{files: files, notes: notes, noted: map[string]bool{}, env: map[string]string{}, volumes: map[string]string{}, reserved: map[string]any{}, service: map[string]any{}}
	return r.convert(args)
}

type dockerCommand struct {
	line  int
	words []string
}

type dockerLexer struct {
	source   string
	at, line int
	commands []dockerCommand
	current  dockerCommand
	word     strings.Builder
	open     bool // A word has started; it may still be empty, as in "".
}

func (l *dockerLexer) endWord() {
	if l.open {
		if len(l.current.words) == 0 {
			l.current.line = l.line
		}
		l.current.words = append(l.current.words, l.word.String())
	}
	l.word.Reset()
	l.open = false
}

func (l *dockerLexer) endCommand() {
	l.endWord()
	if len(l.current.words) > 0 {
		l.commands = append(l.commands, l.current)
	}
	l.current = dockerCommand{}
}

// continuation accepts the POSIX, PowerShell and cmd markers. Spaces after a
// marker are a common copy mistake with no other sensible meaning.
func (l *dockerLexer) continuation() (matched bool, err error) {
	rest := strings.TrimLeft(l.source[l.at+1:], " \t")
	if rest == "" && (l.source[l.at] != '^' || !l.open) {
		return false, fmt.Errorf("line %d: the command ends with a line continuation; paste the missing lines or remove it", l.line)
	}
	if !strings.HasPrefix(rest, "\n") {
		return false, nil
	}
	next := len(l.source) - len(rest)
	if next > l.at+1 {
		l.endWord()
	}
	l.at = next + 1
	l.line++
	return true, nil
}

var (
	dockerVariable    = regexp.MustCompile(`^\$\{?([A-Z_][A-Z0-9_]*)`)
	dockerVariableUse = regexp.MustCompile(`^\$(?:[A-Za-z0-9_{(?!@*#$-])`)
	dockerFolderUse   = regexp.MustCompile(`^(?:\$\{?(?:PWD|HOME)\b|\$\(\s*pwd|` + "`" + `\s*pwd)`)
	dockerLongFlag    = regexp.MustCompile(`^--[A-Za-z][A-Za-z0-9-]{0,63}$`)
	dockerKey         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)
)

// expansion describes an unsupported substitution by variable or option name.
// Anything else in the word may belong to a secret, so only the line is given.
func (l *dockerLexer) expansion() error {
	rest := l.source[l.at:]
	part := "a value"
	previous := ""
	if n := len(l.current.words); n > 0 {
		previous = l.current.words[n-1]
	}
	word := l.word.String()
	inline, isEnv := strings.CutPrefix(word, "--env=")
	isEnv = isEnv || previous == "-e" || previous == "--env"
	key, _, hasValue := strings.Cut(inline, "=")
	if hasValue && (isEnv && dockerKey.MatchString(key) || dockerLongFlag.MatchString(key)) {
		part = "the value of " + key
	} else if match := dockerVariable.FindStringSubmatch(rest); match != nil && word == "" {
		part = "$" + match[1]
	}
	message := fmt.Sprintf("line %d: %s uses a shell variable, which Hakopod cannot read; write the real value, or put it in single quotes if the $ belongs to it", l.line, part)
	if rest[0] == '`' || strings.HasPrefix(rest, "$(") {
		message = fmt.Sprintf("line %d: %s uses $(...) or backticks, which Hakopod never runs; write the real value", l.line, part)
	}
	if dockerFolderUse.MatchString(rest) {
		message += ". For a folder, use a named volume instead, such as data:/data"
	}
	return errors.New(message)
}

func splitDockerCommands(source string) ([]dockerCommand, error) {
	source = strings.ReplaceAll(strings.ReplaceAll(source, "\r\n", "\n"), "\r", "\n")
	l := &dockerLexer{source: source, line: 1}
	quote, quoteLine := byte(0), 0
	for l.at < len(source) {
		c := source[l.at]
		next := byte(0)
		if l.at+1 < len(source) {
			next = source[l.at+1]
		}
		if c == '\n' && quote != 0 {
			l.line++
		}
		if quote != 0 && c == quote {
			quote = 0
			l.at++
			continue
		}
		if quote == '\'' {
			l.word.WriteByte(c)
			l.at++
			continue
		}
		// Both unquoted and double-quoted text expand variables and commands.
		if c == '$' && dockerVariableUse.MatchString(source[l.at:]) || c == '$' && quote == 0 && (next == '\'' || next == '"') {
			return nil, l.expansion()
		}
		if quote == '"' {
			switch {
			case c == '`':
				return nil, l.expansion()
			case c == '\\' && next == '\n':
				l.line++
				l.at += 2
			case c == '\\' && next != 0 && strings.IndexByte("$`\"\\", next) >= 0:
				l.word.WriteByte(next)
				l.at += 2
			default:
				l.word.WriteByte(c)
				l.at++
			}
			continue
		}
		if c == '\\' || c == '`' || c == '^' {
			matched, err := l.continuation()
			if err != nil {
				return nil, err
			}
			if matched {
				continue
			}
		}
		switch c {
		case '`':
			return nil, l.expansion()
		case '\\':
			l.word.WriteByte(next)
			l.open = true
			l.at++
		case '\'', '"':
			quote, quoteLine = c, l.line
			l.open = true
		case ' ', '\t':
			l.endWord()
		case '\n':
			l.endCommand()
			l.line++
		case ';':
			l.endCommand()
		case '&', '|', '<', '>', '(', ')':
			if c == '&' && next == '&' {
				l.endCommand()
				l.at++
				break
			}
			return nil, fmt.Errorf("line %d: pipes, redirects and background commands cannot be imported; put a value containing %c in quotes, and replace a <placeholder> with the real value", l.line, c)
		case '#':
			if !l.open {
				if end := strings.IndexByte(source[l.at:], '\n'); end >= 0 {
					l.at += end
				} else {
					l.at = len(source)
				}
				continue
			}
			fallthrough
		default:
			l.word.WriteByte(c)
			l.open = true
		}
		l.at++
	}
	if quote != 0 {
		return nil, fmt.Errorf("line %d: a quote is opened but never closed", quoteLine)
	}
	l.endCommand()
	return l.commands, nil
}

var dockerShortFlags = map[byte]string{'d': "detach", 'e': "env", 'h': "hostname", 'i': "interactive", 'l': "label", 'm': "memory", 'p': "publish", 't': "tty", 'u': "user", 'v': "volume", 'w': "workdir"}

// True marks options that work without a value, such as --rm.
var dockerFlags = map[string]bool{
	"detach": true, "interactive": true, "tty": true, "rm": true, "init": true, "read-only": true, "privileged": true,
	"name": false, "publish": false, "expose": false, "env": false, "env-file": false, "volume": false, "mount": false,
	"workdir": false, "user": false, "entrypoint": false, "restart": false, "pull": false, "platform": false,
	"hostname": false, "label": false, "network": false, "net": false, "shm-size": false, "memory": false, "cpus": false,
	"stop-timeout": false, "cap-add": false, "device": false, "gpus": false, "pid": false, "ipc": false, "security-opt": false,
}

var dockerRefused = map[string]string{
	"privileged":   "it gives the container control of the whole machine",
	"cap-add":      "Hakopod does not grant extra system privileges to containers",
	"device":       "services cannot use hardware of the machine directly",
	"gpus":         "GPU access is not converted; set it up for the service in Hakopod after importing",
	"pid":          "services cannot share processes with the machine or another container",
	"ipc":          "services cannot share memory with the machine or another container",
	"security-opt": "Hakopod applies its own container security settings",
}

// These options do not change the generated service, so people are told why.
var dockerNotes = map[string]string{
	"detach":      "-d is not needed; services always run in the background.",
	"interactive": "-i and -t were left out; a service runs without an attached terminal.",
	"rm":          "--rm was left out; Hakopod removes replaced containers itself and keeps named volumes.",
	"init":        "--init was left out; Hakopod does not add an init process.",
	"pull":        "--pull was left out; Hakopod resolves the image tag when you deploy.",
	"hostname":    "--hostname was left out; other services reach this one by its service name.",
	"label":       "--label was left out; container labels are not copied.",
	"network":     "--network is not needed; services in one application already share a private network.",
	"shm-size":    "--shm-size was left out; the shared memory size is not converted. Check the image documentation if it needs more than the default.",
	"restart":     "--restart is not needed; Hakopod restarts long-running services. Use Stop service to suspend them.",
}

type dockerRunReader struct {
	files    map[string]string
	notes    []string
	options  []string
	noted    map[string]bool
	env      map[string]string
	envFiles []string
	name     string
	ports    []string
	expose   []string
	mounts   []any
	volumes  map[string]string // Hakopod name to the name in the command.
	reserved map[string]any
	service  map[string]any
}

// dockerLiteral keeps the Compose importer from expanding a literal dollar.
func dockerLiteral(value string) string { return strings.ReplaceAll(value, "$", "$$") }

func dockerLiterals(values []string) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = dockerLiteral(value)
	}
	return out
}

func (r *dockerRunReader) convert(args []string) (DockerRun, error) {
	args, err := r.flags(args)
	if err != nil {
		return DockerRun{}, err
	}
	if len(args) == 0 {
		return DockerRun{}, errors.New("docker run: the image name is missing")
	}
	image := args[0]
	if !dockerImage.MatchString(image) {
		return DockerRun{}, errors.New("docker run: the first word after the options is not an image name; quote values that contain spaces and use plain - characters for options")
	}
	r.service["image"] = image
	if len(args) > 1 {
		r.service["command"] = dockerLiterals(args[1:])
	}
	source := r.name
	if source == "" {
		source, _, _ = strings.Cut(image, "@")
		source, _, _ = strings.Cut(path.Base(source), ":")
	}
	name := dockerName(source, "app")
	field := "services." + name + ": "
	if r.name != "" && name != r.name {
		r.notes = append(r.notes, field+"the name was changed from "+strconv.Quote(r.name)+" to fit Hakopod names. Update other services that use the old name.")
	}
	for _, option := range r.options {
		r.notes = append(r.notes, field+dockerNotes[option])
	}
	if port := dockerWebPort(r.ports); port != "" {
		r.notes = append(r.notes, field+"container port "+port+" usually serves HTTP, but it stays private. To open it in a browser, turn on Public HTTP endpoint for the service or set public = true in the generated TOML.")
	}
	for _, arg := range args[1:] {
		if option := dockerSecretOption.FindString(arg); option != "" || sensitiveEnv("", arg) {
			if option == "" {
				option = "a password or token"
			}
			r.notes = append(r.notes, field+"the command contains "+strings.TrimSuffix(option, "=")+". Commands are saved as plain text, so use an application secret instead if the image can read one.")
			break
		}
	}
	if len(r.reserved) > 0 {
		r.service["deploy"] = map[string]any{"resources": map[string]any{"reservations": r.reserved}}
	}
	if len(r.ports) > 0 {
		r.service["ports"] = dockerLiterals(r.ports)
	}
	if len(r.expose) > 0 {
		r.service["expose"] = dockerLiterals(r.expose)
	}
	document := map[string]any{"name": name, "services": map[string]any{name: r.service}}
	if len(r.mounts) > 0 {
		r.service["volumes"] = r.mounts
		volumes := map[string]any{}
		for volume := range r.volumes {
			volumes[volume] = nil
		}
		document["volumes"] = volumes
	}
	files, err := r.environment()
	if err != nil {
		return DockerRun{}, err
	}
	// JSON is valid YAML. The YAML encoder's block scalars can lose leading line
	// breaks in arguments, and plain words such as << have special meanings.
	data, err := json.Marshal(document)
	if err != nil {
		return DockerRun{}, errors.New("docker run: could not convert the command")
	}
	return DockerRun{YAML: data, EnvFiles: files, Notes: r.notes}, nil
}

var (
	dockerImage        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]*$`)
	dockerVolume       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	dockerDrivePath    = regexp.MustCompile(`^[A-Za-z]:[^:]*:[/\\]`)
	dockerSecretOption = regexp.MustCompile(`(?i)^-{1,2}[a-z0-9_.-]*(?:pass|passwd|password|secret|token|api-?key)(?:=|$)`)
	dockerRestart      = regexp.MustCompile(`^(?:no|always|unless-stopped|on-failure(?::[0-9]+)?)$`)
)

// dockerName makes a name valid for Hakopod, or returns the fallback.
func dockerName(value, fallback string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(value) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' && b.Len() > 0 {
			b.WriteRune(c)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteByte('-')
		}
	}
	name := strings.TrimRight(b.String()[:min(b.Len(), 40)], "-")
	if name == "" {
		return fallback
	}
	return name
}

// dockerWebPort returns the only published TCP port if it is a usual HTTP port.
func dockerWebPort(ports []string) string {
	found := ""
	for _, port := range ports {
		port, protocol, _ := strings.Cut(port[strings.LastIndexByte(port, ':')+1:], "/")
		if strings.EqualFold(protocol, "udp") || port == found {
			continue
		}
		if found != "" || !slices.Contains([]string{"80", "3000", "3001", "5000", "5678", "8000", "8080", "8081", "8888", "9000"}, port) {
			return ""
		}
		found = port
	}
	return found
}

// flags applies the options before the image and returns the image and command.
func (r *dockerRunReader) flags(args []string) ([]string, error) {
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" {
			return args[1:], nil
		}
		if len(arg) < 2 || arg[0] != '-' {
			return args, nil
		}
		args = args[1:]
		if strings.HasPrefix(arg, "--") {
			label, value, inline := strings.Cut(arg, "=")
			alone, known := dockerFlags[label[2:]]
			if !known {
				if !dockerLongFlag.MatchString(label) {
					return nil, errors.New("docker run: an option name is not valid; check the quotes around the values")
				}
				return nil, fmt.Errorf("%s: this option cannot be imported; remove it or set up the equivalent in Hakopod after importing", label)
			}
			if !inline && !alone {
				if len(args) == 0 {
					return nil, fmt.Errorf("%s: a value is missing", label)
				}
				value, args = args[0], args[1:]
			}
			if !inline && alone {
				value = "true"
			}
			if err := r.apply(label[2:], label, value); err != nil {
				return nil, err
			}
			continue
		}
		for i := 1; i < len(arg); i++ {
			name, known := dockerShortFlags[arg[i]]
			if !known {
				if !dockerLongFlag.MatchString("--" + arg[i:i+1]) {
					return nil, errors.New("docker run: a short option is not a letter; check the quotes around the values")
				}
				return nil, fmt.Errorf("-%c: this option cannot be imported; remove it or set up the equivalent in Hakopod after importing", arg[i])
			}
			label, value := "-"+arg[i:i+1], "true"
			if !dockerFlags[name] {
				if value = strings.TrimPrefix(arg[i+1:], "="); i+1 == len(arg) {
					if len(args) == 0 {
						return nil, fmt.Errorf("%s: a value is missing", label)
					}
					value, args = args[0], args[1:]
				}
				i = len(arg)
			}
			if err := r.apply(name, label, value); err != nil {
				return nil, err
			}
		}
	}
	return nil, nil
}

func (r *dockerRunReader) apply(name, label, value string) error {
	if dockerFlags[name] {
		on, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("%s: use true or false", label)
		}
		if name == "read-only" {
			r.service["read_only"] = on
			return nil
		}
		if !on {
			return nil
		}
	}
	if reason := dockerRefused[name]; reason != "" {
		return fmt.Errorf("%s: not available, because %s. Remove it if the image works without it", label, reason)
	}
	switch name {
	case "net":
		name = "network"
	case "tty":
		name = "interactive"
	case "name":
		if !dockerVolume.MatchString(value) {
			return fmt.Errorf("%s: use letters, digits, dots, hyphens or underscores", label)
		}
		r.name = value
	case "publish":
		r.ports = append(r.ports, value)
	case "expose":
		r.expose = append(r.expose, value)
	case "env":
		return r.variable(label, value)
	case "env-file":
		return r.environmentFile(value)
	case "volume":
		return r.volume(label, value)
	case "mount":
		return r.mount(value)
	case "workdir":
		r.service["working_dir"] = dockerLiteral(value)
	case "user":
		r.service["user"] = dockerLiteral(value)
	case "entrypoint":
		// Docker treats this as one executable, not as a command line.
		r.service["entrypoint"] = []string{}
		if value != "" {
			r.service["entrypoint"] = []string{dockerLiteral(value)}
		}
	case "platform":
		r.service["platform"] = dockerLiteral(value)
	case "memory", "cpus":
		return r.limit(name, label, value)
	case "stop-timeout":
		seconds, err := strconv.Atoi(value)
		if err != nil || seconds < 1 || seconds > 3600 {
			return fmt.Errorf("%s: use 1–3600 seconds", label)
		}
		r.service["x-hakopod"] = map[string]any{"termination_grace_seconds": seconds}
	case "restart":
		if !dockerRestart.MatchString(value) {
			return fmt.Errorf("%s: use no, always, unless-stopped or on-failure", label)
		}
	}
	if name == "network" && (value == "host" || value == "none" || strings.HasPrefix(value, "container:")) {
		return fmt.Errorf("%s: host, none and container networks are not available, because every service has its own private network address. Remove it if the image works without it", label)
	}
	if dockerNotes[name] != "" && !r.noted[name] {
		r.noted[name] = true
		r.options = append(r.options, name)
	}
	return nil
}

// limit maps --memory and --cpus. A limit below the reservation of the default
// size also lowers that reservation, which would otherwise make it invalid.
func (r *dockerRunReader) limit(name, label, value string) error {
	key, limit, reserved := "mem_limit", "memory_limit", Profiles["small"].MemoryRequest
	if name == "cpus" {
		key, limit, reserved = "cpus", "cpu_limit", Profiles["small"].CPURequest
	}
	var s Service
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: dockerLiteral(value)}
	if err := (&composeReader{}).resourceValue(&s, node, limit, name == "memory", label); err != nil {
		return err
	}
	quantity := s.Resources.MemoryLimit
	if name == "cpus" {
		quantity = s.Resources.CPULimit
	}
	r.service[key] = value
	delete(r.reserved, name)
	if parsed := resource.MustParse(quantity); parsed.Cmp(resource.MustParse(reserved)) < 0 {
		r.reserved[name] = value
	}
	return nil
}

func (r *dockerRunReader) variable(label, assignment string) error {
	key, value, ok := strings.Cut(assignment, "=")
	if !envPattern.MatchString(key) || len(key) > 128 {
		if ok && dockerKey.MatchString(key) {
			return fmt.Errorf("%s %s: variable names can only use letters, digits and underscores in Hakopod", label, key)
		}
		return fmt.Errorf("%s: write the variable as NAME=value", label)
	}
	if !ok {
		return fmt.Errorf("%s %s: write the value as %s=value; Hakopod cannot read variables from your computer", label, key, key)
	}
	if value == "" && sensitiveEnv(key, value) {
		return fmt.Errorf("%s %s: write a value; secrets cannot be empty", label, key)
	}
	if len(value) > 4096 && !sensitiveEnv(key, value) {
		return fmt.Errorf("%s %s: use a value of at most 4096 bytes", label, key)
	}
	r.env[key] = value // As in Docker, the last value wins.
	if len(r.env) > 128 {
		return fmt.Errorf("%s: at most 128 variables", label)
	}
	return nil
}

func (r *dockerRunReader) environmentFile(value string) error {
	value = path.Clean(strings.ReplaceAll(value, `\`, "/"))
	base := path.Base(value)
	var matches []string
	for name := range r.files {
		if name == value {
			matches = []string{name}
			break
		}
		if path.Base(name) == base {
			matches = append(matches, name)
		}
	}
	if len(matches) == 0 {
		return fmt.Errorf("--env-file: attach %s under Environment files, then convert again", strconv.Quote(base))
	}
	if len(matches) > 1 {
		return fmt.Errorf("--env-file: more than one attached file is named %s; remove the ones you do not need", strconv.Quote(base))
	}
	// A repeated file counts at its last position.
	r.envFiles = slices.DeleteFunc(r.envFiles, func(name string) bool { return name == matches[0] })
	r.envFiles = append(r.envFiles, matches[0])
	return nil
}

// environment adds -e values as one more literal file after the attached ones.
func (r *dockerRunReader) environment() (map[string]string, error) {
	files := map[string]string{}
	for name, body := range r.files {
		if !slices.Contains(r.envFiles, name) {
			return nil, fmt.Errorf("env_file: %s is attached, but the command has no --env-file option for it; remove the file or add the option", strconv.Quote(name))
		}
		files[name] = body
	}
	names := r.envFiles
	if len(r.env) > 0 {
		generated := "docker-run.env"
		for i := 2; ; i++ {
			if _, taken := files[generated]; !taken {
				break
			}
			generated = fmt.Sprintf("docker-run-%d.env", i)
		}
		var body strings.Builder
		escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
		for key, value := range r.env {
			body.WriteString(key + `="` + escape.Replace(value) + "\"\n")
		}
		files[generated] = body.String()
		names = append(names, generated)
	}
	if len(names) > 0 {
		r.service["env_file"] = names
	}
	return files, nil
}

func (r *dockerRunReader) volume(label, value string) error {
	source, target, ok := strings.Cut(value, ":")
	if strings.Contains(value, "docker.sock") {
		return r.hostPath(label, true)
	}
	if !ok && strings.HasPrefix(value, "/") {
		return fmt.Errorf("%s: this volume has no name; write a name before the path, such as data:/data", label)
	}
	if dockerDrivePath.MatchString(value) || !dockerVolume.MatchString(source) {
		return r.hostPath(label, false)
	}
	name, err := r.volumeName(label, source)
	if err != nil {
		return err
	}
	target, mode, hasMode := strings.Cut(target, ":")
	mount := name + ":" + dockerPath(target)
	if hasMode {
		mount += ":" + mode
	}
	r.mounts = append(r.mounts, dockerLiteral(mount))
	return nil
}

// dockerPath accepts the trailing slash that install pages often add.
func dockerPath(target string) string {
	if len(target) > 1 {
		return strings.TrimRight(target, "/")
	}
	return target
}

func (r *dockerRunReader) hostPath(label string, socket bool) error {
	if socket {
		return fmt.Errorf("%s: the Docker socket is not available, because it gives the container control of the whole machine. An image that needs it cannot run in Hakopod", label)
	}
	return fmt.Errorf("%s: folders and files from your computer cannot be mounted. Remove the option or use a named volume instead, such as data:/data. It starts empty; existing files are not copied", label)
}

func (r *dockerRunReader) volumeName(label, source string) (string, error) {
	name := dockerName(source, "data")
	previous, exists := r.volumes[name]
	if exists && previous != source {
		return "", fmt.Errorf("%s: volumes %s and %s would both be named %s; rename one of them", label, previous, source, name)
	}
	if !exists && name != source {
		r.notes = append(r.notes, "volumes."+name+": the name was changed from "+source+" to fit Hakopod names.")
	}
	r.volumes[name] = source
	return name, nil
}

func (r *dockerRunReader) mount(value string) error {
	fields, err := csv.NewReader(strings.NewReader(value)).Read()
	if err != nil {
		return errors.New("--mount: use type=volume,source=data,target=/data")
	}
	kind, source, target, readOnly := "volume", "", "", false
	for _, field := range fields {
		key, v, hasValue := strings.Cut(field, "=")
		switch strings.ToLower(key) {
		case "type":
			kind = v
		case "source", "src":
			source = v
		case "target", "destination", "dst":
			target = v
		case "readonly", "ro":
			readOnly = true
			if hasValue {
				if readOnly, err = strconv.ParseBool(v); err != nil {
					return errors.New("--mount: use readonly, readonly=true or readonly=false")
				}
			}
		default:
			return errors.New("--mount: only type, source, target and readonly can be imported")
		}
	}
	if strings.Contains(source, "docker.sock") {
		return r.hostPath("--mount", true)
	}
	if kind == "bind" {
		return r.hostPath("--mount", false)
	}
	if kind != "volume" {
		return errors.New("--mount: only type=volume can be imported; add temporary storage in Hakopod after importing")
	}
	if source == "" {
		return errors.New("--mount: this volume has no name; add one, such as source=data")
	}
	if !dockerVolume.MatchString(source) {
		return r.hostPath("--mount", false)
	}
	name, err := r.volumeName("--mount", source)
	if err != nil {
		return err
	}
	r.mounts = append(r.mounts, map[string]any{"type": "volume", "source": name, "target": dockerLiteral(dockerPath(target)), "read_only": readOnly})
	return nil
}
