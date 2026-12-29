package spec

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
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
	Service  string
}

// ImportDockerRun converts one pasted docker run command through the Compose
// importer. No shell or container engine runs and no variable is expanded.
func ImportDockerRun(command, name string, variables map[string]string, base *Application, files map[string]string, bind func(string, string) string) (ComposeImport, error) {
	run, err := ParseDockerRun(command, files)
	if err != nil {
		return ComposeImport{}, err
	}
	result, err := importCompose(run.YAML, name, variables, base, run.EnvFiles, bind, true)
	if err != nil {
		return ComposeImport{}, err
	}
	notes := run.Notes
	if secrets := slices.Sorted(maps.Keys(result.Spec.Services[run.Service].Secrets)); len(secrets) > 0 {
		notes = append(notes, "services."+run.Service+": saved as application secrets, so the values are not in the TOML: "+strings.Join(secrets, ", ")+".")
	}
	result.Warnings = append(notes, result.Warnings...)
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
	command = strings.ReplaceAll(strings.ReplaceAll(command, "\r\n", "\n"), "\r", "\n")
	// YAML and TOML cannot carry these. They are never typed on purpose.
	for i, c := range command {
		if unicode.IsControl(c) && c != '\n' && c != '\t' || c == '\ufeff' && i > 0 || c == '\ufffe' || c == '\uffff' {
			return DockerRun{}, fmt.Errorf("line %d: there is an invisible control character; delete it or type the line again", 1+strings.Count(command[:i], "\n"))
		}
	}
	commands, err := splitDockerCommands(strings.TrimPrefix(command, "\ufeff"))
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
	rest := strings.TrimLeftFunc(l.source[l.at+1:], func(c rune) bool { return c != '\n' && dockerSpace(c) })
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
	dockerVariableUse = regexp.MustCompile(`^\$(?:[A-Za-z0-9_{(?!@*#$-])`)
	dockerFolderUse   = regexp.MustCompile(`^(?:\$\{?(?:PWD|HOME)\b|\$\(\s*pwd|` + "`" + `\s*pwd)`)
	dockerLongFlag    = regexp.MustCompile(`^--[A-Za-z][A-Za-z0-9-]{0,63}$`)
	dockerKey         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,127}$`)
)

// dockerValueOption returns the option in word that takes the next word as its
// value: --name, or -p in -dp.
func dockerValueOption(word string) string {
	if name, long := strings.CutPrefix(word, "--"); long {
		if alone, known := dockerFlag(name); known && !alone {
			return word
		}
		return ""
	}
	for i := 1; i < len(word); i++ {
		alone, known := dockerFlag(dockerShortFlags[word[i]])
		if !known || !alone && i+1 < len(word) {
			return ""
		}
		if !alone {
			return "-" + word[i:i+1]
		}
	}
	return ""
}

// openOption returns the option before the image that still needs its value.
func (l *dockerLexer) openOption() (label string, options bool) {
	words := l.current.words
	at := slices.Index(words, "run")
	if at < 0 {
		return "", false
	}
	for _, word := range words[at+1:] {
		if label != "" {
			label = ""
			continue
		}
		if len(word) < 2 || word[0] != '-' {
			return "", false
		}
		label = dockerValueOption(word)
	}
	return label, true
}

// expansion describes an unsupported substitution by option and variable name.
// Anything else in the word may belong to a secret, so it is not repeated.
func (l *dockerLexer) expansion() error {
	rest := l.source[l.at:]
	part := "an argument"
	if label, options := l.openOption(); options {
		value := l.word.String()
		if label == "" {
			label, value, _ = strings.Cut(value, "=")
		}
		if dockerValueOption(label) != "" {
			part = "the value of " + label
			key, _, ok := strings.Cut(value, "=")
			if ok && (label == "-e" || label == "--env") && dockerKey.MatchString(key) {
				part = "the value of " + key
			}
		}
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

// dockerSpace includes the spaces that web pages and chat apps put into text.
func dockerSpace(c rune) bool { return unicode.IsSpace(c) }

func splitDockerCommands(source string) ([]dockerCommand, error) {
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
			// Install pages mark lines as `#optional`, which a shell turns into nothing.
			if end := strings.IndexAny(source[l.at+1:], "`\n"); next == '#' && end >= 0 && source[l.at+1+end] == '`' {
				l.at += end + 2
				continue
			}
			return nil, l.expansion()
		case '\\':
			_, size := utf8.DecodeRuneInString(source[l.at+1:])
			l.word.WriteString(source[l.at+1 : l.at+1+size])
			l.open = true
			l.at += size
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
			r, size := utf8.DecodeRuneInString(source[l.at:])
			switch {
			case strings.ContainsRune("\u2018\u2019\u201a\u201b\u201c\u201d\u201e\u201f", r):
				return nil, fmt.Errorf("line %d: replace curly quotes with straight quotes, \" or '", l.line)
			case dockerSpace(r):
				l.endWord()
			case r != '\u200b' && r != '\u2060': // Zero-width characters have no meaning here.
				l.word.WriteRune(r)
				l.open = true
			}
			l.at += size
			continue
		}
		l.at++
	}
	if quote != 0 {
		return nil, fmt.Errorf("line %d: a quote is opened but never closed", quoteLine)
	}
	l.endCommand()
	return l.commands, nil
}

var dockerShortFlags = map[byte]string{'P': "publish-all", 'a': "attach", 'c': "cpu-shares", 'd': "detach", 'e': "env", 'h': "hostname", 'i': "interactive", 'l': "label", 'm': "memory", 'p': "publish", 't': "tty", 'u': "user", 'v': "volume", 'w': "workdir"}

// True marks options that work without a value, such as --rm.
var dockerFlags = map[string]bool{
	"detach": true, "interactive": true, "tty": true, "rm": true, "init": true, "read-only": true, "privileged": true,
	"name": false, "publish": false, "expose": false, "env": false, "env-file": false, "volume": false, "mount": false,
	"workdir": false, "user": false, "entrypoint": false, "restart": false, "pull": false, "platform": false,
	"hostname": false, "label": false, "network": false, "net": false, "shm-size": false, "memory": false, "cpus": false,
	"stop-timeout": false, "network-alias": false, "add-host": false, "cap-add": false, "device": false, "gpus": false, "pid": false, "ipc": false, "security-opt": false,
}

// These options are known only so that one error can list every problem: their
// values must be skipped to find the next option.
var (
	dockerUnsupported      = strings.Fields("annotation attach blkio-weight cap-drop cgroup-parent cgroupns cidfile cpu-period cpu-quota cpu-shares cpuset-cpus cpuset-mems device-cgroup-rule dns dns-option dns-search domainname group-add health-cmd health-interval health-retries health-start-period health-timeout ip ip6 label-file link log-driver log-opt mac-address memory-reservation memory-swap memory-swappiness oom-score-adj pids-limit runtime stop-signal storage-opt sysctl tmpfs ulimit userns uts volume-driver volumes-from")
	dockerUnsupportedAlone = strings.Fields("no-healthcheck oom-kill-disable publish-all")
)

// dockerFlag reports whether an option is known and works without a value.
func dockerFlag(name string) (alone, known bool) {
	if alone, known = dockerFlags[name]; known {
		return alone, true
	}
	alone = slices.Contains(dockerUnsupportedAlone, name)
	return alone, alone || slices.Contains(dockerUnsupported, name)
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
	"detach":          "-d is not needed; services always run in the background.",
	"foreground":      "-d=false has no effect; services always run in the background.",
	"network-alias":   "the network alias was left out; other services reach this one by its service name. Update the ones that use the alias.",
	"network-details": "--network details such as a fixed IP address were left out.",
	"interactive":     "-i and -t were left out; a service runs without an attached terminal.",
	"rm":              "--rm was left out; Hakopod removes replaced containers itself and keeps named volumes.",
	"init":            "--init was left out; Hakopod does not add an init process.",
	"pull":            "--pull was left out; Hakopod resolves the image tag when you deploy.",
	"hostname":        "--hostname was left out; other services reach this one by its service name.",
	"label":           "--label was left out; container labels are not copied.",
	"network":         "--network is not needed; services in one application already share a private network.",
	"shm-size":        "--shm-size was left out; the shared memory size is not converted. Check the image documentation if it needs more than the default.",
	"restart":         "--restart is not needed; Hakopod restarts long-running services. Use Stop service to suspend them.",
}

type dockerRunReader struct {
	files    map[string]string
	notes    []string
	options  []string
	noted    map[string]bool
	env      map[string]string
	envFiles []string
	name     string
	restart  string
	problems []error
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
	args = r.flags(args)
	if err := r.problem(); err != nil {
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
	if name != source {
		from := "the image name "
		if r.name != "" {
			from = "--name "
		}
		r.notes = append(r.notes, field+"the service name was changed from "+from+strconv.Quote(source)+" to fit Hakopod names. Use the new name in services that connect to this one.")
	}
	for _, option := range r.options {
		note := dockerNotes[option]
		if option == "restart" && (r.restart == "no" || strings.HasPrefix(r.restart, "on-failure")) {
			note = "--restart " + r.restart + " is not kept; Hakopod restarts the service whenever it stops, also after a normal exit. Use Stop service to suspend it."
		}
		r.notes = append(r.notes, field+note)
	}
	for _, note := range append(dockerPortNotes(name, r.ports), dockerArgumentNotes(args[1:])...) {
		r.notes = append(r.notes, field+note)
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
	return DockerRun{YAML: data, EnvFiles: files, Notes: r.notes, Service: name}, nil
}

var (
	dockerImage      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]*$`)
	dockerVolume     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	dockerDrivePath  = regexp.MustCompile(`^[A-Za-z]:[^:]*:[/\\]`)
	dockerHostPort   = regexp.MustCompile(`:[0-9]+:[0-9]+(?:/[a-z]+)?$`)
	dockerSecretKey  = regexp.MustCompile(`(?i)PASS|PWD|TOKEN|SECRET|CREDENTIAL|(?:^|_)(?:KEY|AUTH)$|(?:API|ACCESS|MASTER|PRIVATE|ENCRYPTION|SIGNING|AUTH|ADMIN|LICENSE)_?KEY`)
	dockerSecretText = regexp.MustCompile(`(?i)://[^/\s]*@|://[^/\s:]+:[^\s]*@|(?:password|passwd|pwd|secret|token|api_?key)["']?\s*[=:]\s*["']?[^\s"']`)
	dockerRestart    = regexp.MustCompile(`^(?:no|always|unless-stopped|on-failure(?::[0-9]+)?)$`)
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

// dockerSensitive is wider than sensitiveEnv: install pages use many names for
// passwords, and the application still receives a value that is a secret by mistake.
func dockerSensitive(key, value string) bool {
	return sensitiveEnv(key, value) || value != "" && (dockerSecretKey.MatchString(key) || dockerSecretText.MatchString(value))
}

// Databases and brokers do not open in a browser, so they get no such advice.
var dockerDataPorts = strings.Fields("1433 1521 1883 2181 2379 3306 4222 5432 5433 5671 5672 6379 6432 7687 8883 9042 9092 9093 9094 11211 26257 27017 27018 33060")

// dockerPortNotes says what happens to published ports and how to open the only
// port that can serve a web page.
func dockerPortNotes(service string, ports []string) []string {
	var tcp, private, notes []string
	for _, port := range ports {
		port, protocol, _ := strings.Cut(port[strings.LastIndexByte(port, ':')+1:], "/")
		if protocol = strings.ToUpper(protocol); protocol == "" {
			protocol = "TCP"
		}
		if label := port + "/" + protocol; !slices.Contains(private, label) {
			private = append(private, label)
			if protocol == "TCP" {
				tcp = append(tcp, port)
			}
		}
	}
	if len(tcp) == 1 && !slices.Contains(dockerDataPorts, tcp[0]) {
		notes = append(notes, "container port "+tcp[0]+" stays private and the host port is not copied. If it serves a web page or an API, turn on Public HTTP endpoint for the service or set public = true in the generated TOML to open it in a browser.")
		private = slices.DeleteFunc(private, func(label string) bool { return label == tcp[0]+"/TCP" })
	}
	if len(private) > 0 {
		notes = append(notes, "container ports stay private and host ports are not copied: "+strings.Join(private, ", ")+". Other services in this application connect to "+service+" on these ports.")
	}
	return notes
}

// dockerArgumentNotes finds Docker options placed after the image, which Docker
// itself passes on without a warning, and arguments that look like secrets.
func dockerArgumentNotes(args []string) []string {
	var options, secrets, notes []string
	add := func(list *[]string, name string) {
		if len(*list) < 5 && !slices.Contains(*list, name) {
			*list = append(*list, name)
		}
	}
	leading := len(args) > 0 && strings.HasPrefix(args[0], "-")
	for i, arg := range args {
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		label, value, inline := strings.Cut(arg, "=")
		long := strings.HasPrefix(arg, "--")
		if inline && long {
			next = value
		} else if len(arg) > 2 && !long && slices.Contains([]string{"-v", "-e", "-p"}, arg[:2]) { // -p80:80
			label, next = arg[:2], arg[2:]
		}
		_, mount, hasMount := strings.Cut(next, ":")
		key, _, hasKey := strings.Cut(next, "=")
		_, known := dockerFlags[strings.TrimPrefix(label, "--")]
		switch {
		case (label == "-v" || label == "--volume") && hasMount && strings.HasPrefix(mount, "/"),
			(label == "-e" || label == "--env") && hasKey && envPattern.MatchString(key),
			(label == "-p" || label == "--publish") && dockerHostPort.MatchString(":"+next),
			// Without a command before them, these can hardly be meant for the program.
			leading && (long && known || len(arg) > 1 && arg[0] == '-' && strings.Trim(arg[1:], "ditpve") == ""):
			add(&options, label)
		}
		label, _, _ = strings.Cut(arg, "=")
		name := strings.ReplaceAll(strings.ReplaceAll(strings.TrimLeft(label, "-"), "-", "_"), ".", "_")
		if (inline || strings.HasPrefix(arg, "-")) && len(label) <= 64 && envPattern.MatchString(name) && (dockerSecretKey.MatchString(name) || sensitiveEnv(name, value)) {
			add(&secrets, label)
		} else if sensitiveEnv("", arg) || dockerSecretText.MatchString(arg) {
			add(&secrets, "a password or token")
		}
	}
	if len(options) > 0 {
		notes = append(notes, "after the image name, everything is passed to the program in the container, including "+strings.Join(options, ", ")+". If you meant a Docker option, put it before the image name and convert again.")
	}
	if len(secrets) > 0 {
		notes = append(notes, "the arguments after the image name contain "+strings.Join(secrets, ", ")+". Arguments are saved as plain text, so use an application secret instead if the image can read one.")
	}
	return notes
}

// dockerFatal marks a problem that no change to the command can solve.
type dockerFatal struct{ error }

// problem returns everything that has to change as one error, the problems that
// rule out the image first.
func (r *dockerRunReader) problem() error {
	var fatal, other []string
	for _, err := range r.problems {
		list := &other
		if _, ok := err.(dockerFatal); ok {
			list = &fatal
		}
		if !slices.Contains(*list, err.Error()) {
			*list = append(*list, err.Error())
		}
	}
	lines := append(fatal, other...)
	if len(lines) == 0 {
		return nil
	}
	if len(lines) == 1 {
		return errors.New(lines[0])
	}
	first := fmt.Sprintf("docker run: %d parts of this command cannot be imported", len(lines))
	if len(lines) > 5 {
		first += "; these are the first 5"
		lines = lines[:5]
	}
	return errors.New(first + "\n" + strings.Join(lines, "\n"))
}

func (r *dockerRunReader) fail(err error) {
	if err != nil {
		r.problems = append(r.problems, err)
	}
}

// flags applies the options before the image and returns the image and command.
// It records problems and goes on, unless the next option cannot be found.
func (r *dockerRunReader) flags(args []string) []string {
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" {
			return args[1:]
		}
		if len(arg) < 2 || arg[0] != '-' {
			return args
		}
		args = args[1:]
		if strings.HasPrefix(arg, "--") {
			label, value, inline := strings.Cut(arg, "=")
			alone, known := dockerFlag(label[2:])
			if !known {
				if !dockerLongFlag.MatchString(label) {
					r.fail(errors.New("docker run: an option name is not valid; check the quotes around the values"))
				} else {
					r.fail(dockerCannotImport(label))
				}
				return nil
			}
			if !inline && !alone {
				if len(args) == 0 {
					r.fail(fmt.Errorf("%s: a value is missing", label))
					return nil
				}
				value, args = args[0], args[1:]
			}
			if !inline && alone {
				value = "true"
			}
			r.fail(r.apply(label[2:], label, value))
			continue
		}
		for i := 1; i < len(arg); i++ {
			name, known := dockerShortFlags[arg[i]]
			if !known {
				if !dockerLongFlag.MatchString("--" + arg[i:i+1]) {
					r.fail(errors.New("docker run: a short option is not a letter; check the quotes around the values"))
				} else {
					r.fail(dockerCannotImport("-" + arg[i:i+1]))
				}
				return nil
			}
			label, value := "-"+arg[i:i+1], "true"
			if alone, _ := dockerFlag(name); !alone {
				if value = strings.TrimPrefix(arg[i+1:], "="); i+1 == len(arg) {
					if len(args) == 0 {
						r.fail(fmt.Errorf("%s: a value is missing", label))
						return nil
					}
					value, args = args[0], args[1:]
				}
				i = len(arg)
			} else if i+1 < len(arg) && arg[i+1] == '=' {
				value = arg[i+2:]
				i = len(arg)
			}
			r.fail(r.apply(name, label, value))
		}
	}
	return nil
}

func dockerCannotImport(label string) error {
	return fmt.Errorf("%s: this option cannot be imported; remove it or set up the equivalent in Hakopod after importing", label)
}

// note records an option that is left out, once and in the order of the command.
func (r *dockerRunReader) note(option string) {
	if !r.noted[option] {
		r.noted[option] = true
		r.options = append(r.options, option)
	}
}

// check asks the Compose importer about one setting, so that its refusals can be
// listed with the others.
func (r *dockerRunReader) check(label, field string, value any) error {
	var node yaml.Node
	if err := node.Encode(map[string]any{"image": "x", field: value}); err != nil {
		return fmt.Errorf("%s: the value is not valid", label)
	}
	_, err := (&composeReader{dockerRun: true}).service("x", &node)
	if err != nil {
		return fmt.Errorf("%s: %s", label, strings.TrimPrefix(err.Error(), "services.x."+field+": "))
	}
	return nil
}

func (r *dockerRunReader) apply(name, label, value string) error {
	if alone, _ := dockerFlag(name); alone {
		on, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("%s: use true or false", label)
		}
		if name == "read-only" {
			r.service["read_only"] = on
			return nil
		}
		if !on {
			if name == "detach" {
				r.note("foreground")
			}
			return nil
		}
	}
	if reason := dockerRefused[name]; reason != "" {
		err := fmt.Errorf("%s: not available, because %s. Remove it if the image works without it", label, reason)
		if name == "privileged" {
			return dockerFatal{err}
		}
		return err
	}
	if _, known := dockerFlags[name]; !known {
		return dockerCannotImport(label)
	}
	switch name {
	case "add-host":
		return fmt.Errorf("%s: extra host names cannot be imported. Remove the option if the application does not need it", label)
	case "network", "net":
		return r.network(label, value)
	case "tty":
		name = "interactive"
	case "name":
		if !dockerVolume.MatchString(value) {
			return fmt.Errorf("%s: use letters, digits, dots, hyphens or underscores", label)
		}
		r.name = value
	case "publish":
		r.ports = append(r.ports, value)
		return r.check(label, "ports", dockerLiterals([]string{value}))
	case "expose":
		r.expose = append(r.expose, value)
		return r.check(label, "expose", dockerLiterals([]string{value}))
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
		return r.check(label, "user", dockerLiteral(value))
	case "entrypoint":
		// Docker treats this as one executable, not as a command line.
		r.service["entrypoint"] = []string{}
		if value != "" {
			r.service["entrypoint"] = []string{dockerLiteral(value)}
		}
		return r.check(label, "entrypoint", r.service["entrypoint"])
	case "platform":
		r.service["platform"] = dockerLiteral(value)
		return r.check(label, "platform", dockerLiteral(value))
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
		r.restart = value
	}
	if dockerNotes[name] != "" {
		r.note(name)
	}
	return nil
}

// network reads NAME, name=NAME,alias=X from Docker and NAME:alias=X from Podman.
func (r *dockerRunReader) network(label, value string) error {
	name := ""
	for i, part := range strings.FieldsFunc(value, func(c rune) bool { return c == ',' || c == ':' }) {
		key, detail, hasDetail := strings.Cut(part, "=")
		switch {
		case !hasDetail && i == 0:
			name = part
		case hasDetail && strings.EqualFold(key, "name"):
			name = detail
		case hasDetail && strings.EqualFold(key, "alias"):
			r.note("network-alias")
		default:
			r.note("network-details")
		}
	}
	if slices.Contains([]string{"host", "none", "container", "ns"}, strings.ToLower(name)) {
		return fmt.Errorf("%s: host, none and container networks are not available, because every service has its own private network address. Remove it if the image works without it", label)
	}
	r.note("network")
	return nil
}

// limit maps --memory and --cpus. A limit below the reservation of the default
// size also lowers that reservation, which would otherwise make it invalid.
func (r *dockerRunReader) limit(name, label, value string) error {
	key, limit, reserved := "mem_limit", "memory_limit", Profiles["small"].MemoryRequest
	if name == "cpus" {
		key, limit, reserved = "cpus", "cpu_limit", Profiles["small"].CPURequest
	}
	if strings.HasPrefix(value, ".") { // Docker accepts .5
		value = "0" + value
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
	if len(value) > 4096 && !dockerSensitive(key, value) {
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
	return r.check(label, "volumes", []string{dockerLiteral(mount)})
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
		return dockerFatal{fmt.Errorf("%s: the Docker socket is not available, because it gives the container control of the whole machine. An image that needs it cannot run in Hakopod", label)}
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
