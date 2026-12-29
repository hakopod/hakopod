package spec

import (
	"maps"
	"math/rand"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Every fixture password contains this text, so one check covers all outputs.
const dockerRunPrivate = "hunter2"

func importDockerRun(t *testing.T, command string, files map[string]string) (ComposeImport, map[string]string, error) {
	t.Helper()
	bound := map[string]string{}
	result, err := ImportDockerRun(command, "", nil, nil, files, func(key, value string) string {
		bound[key] = value
		return "bound-" + strings.ToLower(strings.ReplaceAll(key, "_", "-"))
	})
	if err != nil && strings.Contains(err.Error(), dockerRunPrivate) {
		t.Fatalf("error repeats a private value: %v", err)
	}
	return result, bound, err
}

func TestDockerRunRealWorldCommands(t *testing.T) {
	tests := []struct {
		title, command, name, image string
		port                        int32
		env, secrets                map[string]string
		mounts, args                []string
		note                        string
	}{
		{title: "uptime kuma", command: "docker run -d --restart=always -p 3001:3001 -v uptime-kuma:/app/data --name uptime-kuma louislam/uptime-kuma:1",
			name: "uptime-kuma", image: "louislam/uptime-kuma:1", port: 3001, mounts: []string{"uptime-kuma:/app/data"}, note: "container port 3001 stays private and the host port is not copied. If it serves a web page"},
		{title: "vaultwarden", command: "docker run --detach --name vaultwarden \\\n  --env DOMAIN=\"https://vw.domain.tld\" \\\n  --env ADMIN_TOKEN=hunter2 \\\n  --volume vw-data:/data/ \\\n  --restart unless-stopped \\\n  --publish 127.0.0.1:8000:80 \\\n  vaultwarden/server:latest",
			name: "vaultwarden", image: "vaultwarden/server:latest", port: 80, env: map[string]string{"DOMAIN": "https://vw.domain.tld"}, secrets: map[string]string{"ADMIN_TOKEN": "hunter2"}, mounts: []string{"vw-data:/data"}},
		{title: "n8n", command: "docker volume create n8n_data\n\ndocker run -it --rm --name n8n -p 5678:5678 -e GENERIC_TIMEZONE=\"Europe/Berlin\" -e TZ=\"Europe/Berlin\" -v n8n_data:/home/node/.n8n docker.n8n.io/n8nio/n8n",
			name: "n8n", image: "docker.n8n.io/n8nio/n8n", port: 5678, env: map[string]string{"GENERIC_TIMEZONE": "Europe/Berlin", "TZ": "Europe/Berlin"}, mounts: []string{"n8n-data:/home/node/.n8n"}, note: "docker volume create was ignored"},
		{title: "postgres", command: "$ docker run --name some-postgres -e POSTGRES_PASSWORD=hunter2 -d postgres",
			name: "some-postgres", image: "postgres", secrets: map[string]string{"POSTGRES_PASSWORD": "hunter2"}},
		{title: "postgres pgdata", command: "docker run -d --name pg -e POSTGRES_PASSWORD='hunter2 $x' -e PGDATA=/var/lib/postgresql/data/pgdata --mount type=volume,src=pgdata,dst=/var/lib/postgresql/data -p 5432:5432 postgres:17",
			name: "pg", image: "postgres:17", port: 5432, env: map[string]string{"PGDATA": "/var/lib/postgresql/data/pgdata"}, secrets: map[string]string{"POSTGRES_PASSWORD": "hunter2 $x"}, mounts: []string{"pgdata:/var/lib/postgresql/data"}},
		{title: "redis command", command: "docker run --name some-redis -d redis redis-server --save 60 1 --loglevel warning",
			name: "some-redis", image: "redis", args: []string{"redis-server", "--save", "60", "1", "--loglevel", "warning"}},
		{title: "redis shared network", command: "docker network create app && docker run -d --network app redis:7-alpine redis-server --appendonly yes",
			name: "redis", image: "redis:7-alpine", args: []string{"redis-server", "--appendonly", "yes"}, note: "--network is not needed"},
		{title: "grafana", command: "docker run -d -p 3000:3000 --name=grafana -e \"GF_SERVER_ROOT_URL=http://my.grafana.server/\" -e GF_PLUGINS_PREINSTALL='grafana-clock-panel, grafana-simple-json' grafana/grafana-enterprise",
			name: "grafana", image: "grafana/grafana-enterprise", port: 3000, env: map[string]string{"GF_SERVER_ROOT_URL": "http://my.grafana.server/", "GF_PLUGINS_PREINSTALL": "grafana-clock-panel, grafana-simple-json"}},
		{title: "powershell", command: "docker run -d `\r\n  --name web `\r\n  -p 8080:80 `\r\n  nginx:alpine\r\n", name: "web", image: "nginx:alpine", port: 80},
		{title: "cmd", command: "docker run -d ^\r\n  -p 8080:80 ^\r\n  nginx:alpine", name: "nginx", image: "nginx:alpine", port: 80},
		{title: "space after continuation", command: "docker run \\  \n  -p 80:80 \\\t\n nginx", name: "nginx", image: "nginx", port: 80},
		{title: "sudo and pull", command: "$ sudo docker pull nginx\n$ sudo docker run -dp 80:80 nginx", name: "nginx", image: "nginx", port: 80, note: "docker pull was ignored"},
		{title: "podman", command: "podman run -dit -p=8080:8080/tcp quay.io/keycloak/keycloak:26.0 start-dev", name: "keycloak", image: "quay.io/keycloak/keycloak:26.0", port: 8080, args: []string{"start-dev"}},
		{title: "container run", command: "docker container run --rm -- hello-world", name: "hello-world", image: "hello-world", note: "--rm was left out"},
		{title: "mysql flags", command: "docker run --name some-mysql -e MYSQL_ROOT_PASSWORD=hunter2 -d mysql:8 --character-set-server=utf8mb4 --collation-server=utf8mb4_unicode_ci",
			name: "some-mysql", image: "mysql:8", secrets: map[string]string{"MYSQL_ROOT_PASSWORD": "hunter2"}, args: []string{"--character-set-server=utf8mb4", "--collation-server=utf8mb4_unicode_ci"}},
		{title: "last variable wins", command: "docker run -e MODE=a -eMODE=b -e EMPTY= nginx", name: "nginx", image: "nginx", env: map[string]string{"MODE": "b", "EMPTY": ""}},
		{title: "credential url", command: "docker run -e DATABASE_URL=postgres://app:hunter2@db/app ghcr.io/umami-software/umami:postgresql-latest",
			name: "umami", image: "ghcr.io/umami-software/umami:postgresql-latest", secrets: map[string]string{"DATABASE_URL": "postgres://app:hunter2@db/app"}},
		{title: "minio", command: "docker run -p 9000:9000 -p 9001:9001 --name minio -v data:/data -e MINIO_ROOT_USER=admin -e MINIO_ROOT_PASSWORD=hunter2 quay.io/minio/minio server /data --console-address \":9001\"",
			name: "minio", image: "quay.io/minio/minio", port: 9000, env: map[string]string{"MINIO_ROOT_USER": "admin"}, secrets: map[string]string{"MINIO_ROOT_PASSWORD": "hunter2"}, mounts: []string{"data:/data"}, args: []string{"server", "/data", "--console-address", ":9001"}},
		{title: "name made valid", command: "docker run --name My_App.1 -p 80:80 registry.example.com:5000/team/App_Server:v1", name: "my-app-1", image: "registry.example.com:5000/team/App_Server:v1", port: 80, note: `changed from --name "My_App.1"`},
		{title: "name from image", command: "docker run registry.example.com:5000/team/app_server:v1", name: "app-server", image: "registry.example.com:5000/team/app_server:v1"},
		{title: "digest", command: "docker run nginx@sha256:" + strings.Repeat("a", 64), name: "nginx", image: "nginx@sha256:" + strings.Repeat("a", 64)},
		{title: "udp dns", command: "docker run -p 53:53/udp --expose 8053 coredns/coredns", name: "coredns", image: "coredns/coredns", port: 8053},
		{title: "left out options", command: "docker run --init --hostname box -l a=hunter2 --shm-size=1g --pull always --network bridge selenium/standalone-chrome", name: "standalone-chrome", image: "selenium/standalone-chrome", note: "--shm-size was left out"},
		{title: "literal dollars", command: `docker run alpine sh -c 'echo $HOME $(date)' "\$X" a\$b "5$"`, name: "alpine", image: "alpine", args: []string{"sh", "-c", "echo $HOME $(date)", "$X", "a$b", "5$"}},
		{title: "secret in command", command: "docker run redis redis-server --requirepass x", name: "redis", image: "redis", args: []string{"redis-server", "--requirepass", "x"}, note: "contain --requirepass. Arguments are saved as plain text"},
		{title: "comments", command: "# start it\ndocker run nginx # the web server\n", name: "nginx", image: "nginx"},
		{title: "adminer", command: "docker run --link some_database:db -p 8080:8080 adminer", image: ""},
	}
	for _, test := range tests {
		t.Run(test.title, func(t *testing.T) {
			result, bound, err := importDockerRun(t, test.command, nil)
			if test.image == "" {
				if err == nil || !strings.HasPrefix(err.Error(), "--link:") {
					t.Fatal("unknown option was not named", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s, ok := result.Spec.Services[test.name]
			if !ok || result.Spec.Name != test.name || len(result.Spec.Services) != 1 {
				t.Fatalf("wrong names: %v", Names(result.Spec))
			}
			if s.Image != test.image || s.Port != test.port || s.Public {
				t.Fatalf("wrong image or port: %s %d public=%v", s.Image, s.Port, s.Public)
			}
			if !slices.Equal(s.Args, test.args) {
				t.Fatalf("wrong command: %q", s.Args)
			}
			if len(s.Env)+len(test.env) > 0 && !reflect.DeepEqual(s.Env, test.env) {
				t.Fatalf("wrong variables: %q", s.Env)
			}
			if len(bound)+len(test.secrets) > 0 && !reflect.DeepEqual(bound, test.secrets) || len(s.Secrets) != len(test.secrets) {
				t.Fatal("wrong secrets")
			}
			var mounts []string
			for _, m := range s.Mounts {
				mounts = append(mounts, m.Volume+":"+m.MountPath)
				if _, ok := result.Spec.Volumes[m.Volume]; !ok {
					t.Fatal("volume is not declared")
				}
			}
			if !slices.Equal(mounts, test.mounts) {
				t.Fatalf("wrong mounts: %q", mounts)
			}
			notes := strings.Join(result.Warnings, "\n")
			if !strings.Contains(notes, test.note) {
				t.Fatalf("missing note %q in:\n%s", test.note, notes)
			}
			if strings.Contains(result.TOML+notes, dockerRunPrivate) {
				t.Fatal("a private value was kept in the configuration or notes")
			}
		})
	}
}

func TestDockerRunRefusals(t *testing.T) {
	tests := []struct{ title, command, want string }{
		{"portainer socket", "docker run -d -p 9443:9443 --name portainer --restart=always -v /var/run/docker.sock:/var/run/docker.sock -v portainer_data:/data portainer/portainer-ce:lts", "Docker socket is not available"},
		{"socket mount", "docker run --mount type=bind,src=/var/run/docker.sock,dst=/var/run/docker.sock x", "Docker socket is not available"},
		{"absolute folder", "docker run -v /srv/app:/data nginx", "existing files are not copied"},
		{"relative folder", "docker run -v ./app:/data nginx", "named volume"},
		{"home folder", "docker run -v ~/app:/data nginx", "named volume"},
		{"windows folder", `docker run -v C:\Users\me:/data nginx`, "named volume"},
		{"windows quoted folder", `docker run -v "C:\Users\me:/data" nginx`, "named volume"},
		{"windows variable folder", "docker run -v %cd%:/data nginx", "named volume"},
		{"bind mount", "docker run --mount type=bind,source=/a,target=/b nginx", "named volume"},
		{"anonymous volume", "docker run -v /data nginx", "has no name"},
		{"tmpfs mount", "docker run --mount type=tmpfs,target=/tmp nginx", "only type=volume"},
		{"volume collision", "docker run -v a_b:/a -v a-b:/b nginx", "would both be named a-b"},
		{"privileged", "docker run --privileged docker:dind", "--privileged: not available"},
		{"capability", "docker run --cap-add=NET_ADMIN x", "--cap-add: not available"},
		{"device", "docker run --device /dev/ttyUSB0 x", "--device: not available"},
		{"gpus", "docker run --gpus=all x", "--gpus: not available"},
		{"pid", "docker run --pid host x", "--pid: not available"},
		{"ipc", "docker run --ipc=host x", "--ipc: not available"},
		{"host network", "docker run --network host x", "--network: host"},
		{"host net", "docker run --net=host x", "--net: host"},
		{"security option", "docker run --security-opt seccomp=unconfined x", "--security-opt: not available"},
		{"unknown value", "docker run --sysctl=hunter2 x", "--sysctl: this option cannot be imported"},
		{"unknown short", "docker run -dZ x", "-Z: this option cannot be imported"},
		{"variable without value", "docker run -e API_KEY x", "-e API_KEY: write the value"},
		{"dotted variable", "docker run -e discovery.type=single-node elasticsearch:8", "-e discovery.type: variable names"},
		{"empty secret", "docker run -e DB_PASSWORD= x", "-e DB_PASSWORD: write a value"},
		{"missing file", "docker run --env-file ./config/app.env x", `attach "app.env"`},
		{"shell variable", `docker run -e DB_PASSWORD="$DB_PASSWORD" x`, "line 1: the value of DB_PASSWORD uses a shell variable"},
		{"dollar in a secret", "docker run \\\n -e DB_PASSWORD=x$hunter2 x", "line 2: the value of DB_PASSWORD"},
		{"dollar in an argument", "docker run x --pass abc$hunter2", "line 1: an argument uses a shell variable"},
		{"braces", "docker run --name=${NAME} x", "the value of --name"},
		{"working folder", "docker run -v ${PWD}/data:/data x", "the value of -v uses a shell variable"},
		{"command folder", `docker run -v "$(pwd):/data" x`, "such as data:/data"},
		{"backticks", "docker run -e ID=`cat hunter2` x", "the value of ID uses $(...) or backticks"},
		{"quoted backticks", "docker run -e \"ID=`cat hunter2`\" x", "never runs"},
		{"two commands", "docker run a\ndocker run b", "line 2: there is more than one"},
		{"other command", "docker run a; hunter2", "line 1: only a docker run command"},
		{"prefix", "DB_PASSWORD=hunter2 docker run x", "only a docker run command"},
		{"other subcommand", "docker compose up -d", "only a docker run command"},
		{"placeholder", "docker run -e DB_PASSWORD=<hunter2> x", "<placeholder>"},
		{"pipe", "docker run x | tee log", "pipes"},
		{"unquoted ampersand", "docker run -e URL=http://x/?a=hunter2&b=1 x", "in quotes"},
		{"open quote", "docker run \\\n -e 'A=hunter2 x", "line 2: a quote is opened"},
		{"cut off", "docker run -d \\", "ends with a line continuation"},
		{"empty", "  \n", "starts with docker run"},
		{"no image", "docker run -d --name x", "image name is missing"},
		{"no value", "docker run -p", "-p: a value is missing"},
		{"typographic dash", "docker run –d nginx", "plain - characters"},
		{"root user", "docker run --user root x", "--user: use a numeric non-root UID"},
		{"port range", "docker run -p 80-90:80-90 x", "ranges are unsupported"},
		{"bad platform", "docker run --platform windows/amd64 x", "--platform: use linux/amd64"},
		{"add host", "docker run --add-host=host.docker.internal:host-gateway x", "--add-host: extra host names cannot be imported. Remove the option if the application does not need it"},
		{"named host network", "docker run --network name=host x", "--network: host"},
		{"upper case host", "docker run --net HOST x", "--net: host"},
		{"container network", "docker run --network=container:db x", "--network: host, none and container"},
		{"curly quotes", "docker run \\\n -e “A=hunter2” x", "line 2: replace curly quotes with straight quotes"},
		{"curly apostrophes", "docker run -e ‘A=hunter2’ x", "replace curly quotes with straight quotes"},
		{"control character", "docker run x \n'a\x1b[0m'", "line 2: there is an invisible control character"},
		{"delete character", "docker run x 'a\x7f'", "invisible control character"},
		{"variable in an option value", "docker run --network net$hunter2 x", "the value of --network uses"},
		{"variable with a secret name", `docker run x --requirepass "$hunter2" `, "line 1: an argument uses"},
		{"variable after a secret", `docker run x -e "hunter2=$X"`, "line 1: an argument uses"},
		{"variable in combined options", "docker run -dp $PORT:80 x", "the value of -p uses"},
		{"backtick command after comment", "docker run -e A=b `date #x` y", "never runs"},
		{"empty cpus", "docker run --cpus . x", "--cpus: use CPU cores"},
		{"too long", "docker run x " + strings.Repeat("a", MaxDockerRunBytes), "at most 32 KiB"},
	}
	for _, test := range tests {
		t.Run(test.title, func(t *testing.T) {
			_, _, err := importDockerRun(t, test.command, nil)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("want %q, got %v", test.want, err)
			}
		})
	}
}

func TestDockerRunQuoting(t *testing.T) {
	tests := []struct {
		command string
		want    []string
	}{
		{`docker run x "a b" 'c d' e\ f`, []string{"a b", "c d", "e f"}},
		{`docker run x a"b c"'d "e'f`, []string{`ab cd "ef`}},
		{`docker run x "" ''`, []string{"", ""}},
		{`docker run x "a\"b\\c\d" 'a\b'`, []string{`a"b\c\d`, `a\b`}},
		{"docker run x ab\\\ncd \"e\\\nf\" 'g\\\nh'", []string{"abcd", "ef", "g\\\nh"}},
		{"docker run x a#b '#c' a^b", []string{"a#b", "#c", "a^b"}},
		{"docker run x 'a;b&&c|d' \"<e>\"", []string{"a;b&&c|d", "<e>"}},
		{"docker run x yes 1 null 1:20 ~ '- a' 'a: b' '&x' '*y' '<<' 2024-01-01", []string{"yes", "1", "null", "1:20", "~", "- a", "a: b", "&x", "*y", "<<", "2024-01-01"}},
	}
	for _, test := range tests {
		result, _, err := importDockerRun(t, test.command, nil)
		if err != nil || !slices.Equal(result.Spec.Services["x"].Args, test.want) {
			t.Errorf("%s\ngot %q %v", test.command, result.Spec.Services["x"].Args, err)
		}
	}
	// Variables take the dotenv route, which has its own quoting.
	for _, value := range []string{`a"b\n\\`, "two\nlines\twith tab", " spaces # hash ", `$HOME ${X} $$`, `\`, "é — 日本"} {
		result, _, err := importDockerRun(t, "docker run -e 'V="+value+"' x", nil)
		if got := result.Spec.Services["x"].Env["V"]; err != nil || got != value {
			t.Errorf("variable %q became %q %v", value, got, err)
		}
	}
}

func TestDockerRunRuntimeOptions(t *testing.T) {
	result, _, err := importDockerRun(t, "docker run --read-only -w /srv -u 1000:1000 --entrypoint 'my tool' --platform linux/arm64 --memory 64m --cpus=0.05 --stop-timeout 45 -v data:/data:ro --mount 'source=logs,target=/logs,readonly' x serve", nil)
	if err != nil {
		t.Fatal(err)
	}
	s := result.Spec.Services["x"]
	if !s.ReadOnlyRootFilesystem || s.WorkingDir != "/srv" || s.RunAsUser != 1000 || s.RunAsGroup != 1000 || !slices.Equal(s.Command, []string{"my tool"}) || s.Architecture != "arm64" || s.TerminationGraceSeconds != 45 {
		t.Fatalf("runtime options lost: %+v", s)
	}
	if s.Resources.MemoryLimit != "64Mi" || s.Resources.MemoryRequest != "64Mi" || s.Resources.CPULimit != "50m" || s.Resources.CPURequest != "50m" {
		t.Fatalf("limits lost: %+v", s.Resources)
	}
	if len(s.Mounts) != 2 || !s.Mounts[0].ReadOnly || !s.Mounts[1].ReadOnly {
		t.Fatalf("read-only mounts lost: %+v", s.Mounts)
	}
	result, _, err = importDockerRun(t, "docker run -m 1g --privileged=false x", nil)
	if err != nil || result.Spec.Services["x"].Resources.MemoryLimit != "1Gi" || result.Spec.Services["x"].Resources.MemoryRequest != "" {
		t.Fatal("larger limit must keep the default reservation", err)
	}
}

func TestDockerRunEnvironmentFiles(t *testing.T) {
	files := map[string]string{"config/app.env": "MODE=file\nKEEP=yes\nAPI_TOKEN=hunter2"}
	result, bound, err := importDockerRun(t, "docker run -e MODE=flag --env-file ./app.env x", files)
	s := result.Spec.Services["x"]
	if err != nil || s.Env["MODE"] != "flag" || s.Env["KEEP"] != "yes" || bound["API_TOKEN"] != "hunter2" || len(files) != 1 {
		t.Fatal("environment file was not used", err)
	}
	if _, _, err = importDockerRun(t, "docker run x", files); err == nil || !strings.Contains(err.Error(), "no --env-file option") {
		t.Fatal("unused file accepted", err)
	}
	files["other/app.env"] = "A=b"
	if _, _, err = importDockerRun(t, "docker run --env-file app.env x", files); err == nil || !strings.Contains(err.Error(), "more than one attached file") {
		t.Fatal("ambiguous file accepted", err)
	}
}

func TestDockerRunAddsToExistingApplication(t *testing.T) {
	base, err := Normalize(Application{Name: "shop", Services: map[string]Service{"web": {Image: "nginx"}}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := ImportDockerRun("docker run redis", "shop", nil, &base, nil, nil)
	if err != nil || result.Spec.Name != "shop" || len(result.Spec.Services) != 2 || len(base.Services) != 1 {
		t.Fatal("service was not added", err)
	}
	if _, err = ImportDockerRun("docker run --name web redis", "shop", nil, &base, nil, nil); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatal("existing service replaced", err)
	}
}

func TestDockerRunStoresCommonPasswordNamesAsSecrets(t *testing.T) {
	secret := []string{"MB_DB_PASS", "MEILI_MASTER_KEY", "TYPESENSE_KEY", "DB_PASS", "WEBPASSWORD", "APIKEY", "SECRETKEYBASE", "BOT_TOKEN_MAIN", "MY_SECRET_VALUE", "KEY", "NEO4J_AUTH", "RCLONE_CREDENTIALS"}
	command := "docker run"
	for _, key := range secret {
		command += " -e " + key + "=hunter2"
	}
	command += " -e JDBC='jdbc:postgresql://app:hunter2@db/app' -e CONN='Host=db;Password=hunter2' -e QUEUE=amqp://hunter2@mq --env-file app.env"
	command += " -e KEYBOARD=us -e TZ=UTC -e URL=https://example.com:8443/a -e DISPLAY_KEY= x"
	result, bound, err := importDockerRun(t, command, map[string]string{"app.env": "SMTP_PASS=hunter2\nMODE=a # comment"})
	if err != nil {
		t.Fatal(err)
	}
	secret = append(secret, "JDBC", "CONN", "QUEUE", "SMTP_PASS")
	slices.Sort(secret)
	s := result.Spec.Services["x"]
	if len(bound) != len(secret) || len(s.Secrets) != len(secret) || strings.Contains(result.TOML, dockerRunPrivate) {
		t.Fatalf("wrong secrets: %v", slices.Collect(maps.Keys(s.Secrets)))
	}
	if want := map[string]string{"KEYBOARD": "us", "TZ": "UTC", "URL": "https://example.com:8443/a", "DISPLAY_KEY": "", "MODE": "a"}; !reflect.DeepEqual(s.Env, want) {
		t.Fatalf("wrong plain variables: %v", s.Env)
	}
	notes := strings.Join(result.Warnings, "\n")
	if !strings.Contains(notes, "saved as application secrets, so the values are not in the TOML: "+strings.Join(secret, ", ")+".") || strings.Contains(notes, dockerRunPrivate) {
		t.Fatal("secret variables are not named:", notes)
	}
	// Other imports keep the shared rule.
	plain, err := ImportComposeWithEnvironmentFiles([]byte("services: {x: {image: x, env_file: a.env}}"), "x", nil, nil, map[string]string{"a.env": "DB_PASS=b"}, nil)
	if err != nil || plain.Spec.Services["x"].Env["DB_PASS"] != "b" {
		t.Fatal("the Compose import changed", err)
	}
}

func TestDockerRunNotes(t *testing.T) {
	const placed = "put it before the image name"
	tests := []struct{ title, command, want, reject string }{
		{"volume after image", "docker run -d redis/redisinsight:latest -v redisinsight:/data", "including -v. If you meant a Docker option, " + placed, ""},
		{"several after image", "docker run nginx -dp 80:80 --name web --restart=always", "including -dp, --name, --restart.", ""},
		{"attached value after image", "docker run nginx nginx -p80:80 -eMODE=x", "including -p, -e.", ""},
		{"program options", "docker run postgres:17 postgres -d 5 -c max_connections=200 -p 5433", "", placed},
		{"program long options", "docker run mysql:8 --character-set-server=utf8mb4", "", placed},
		{"program name option", "docker run nats nats-server --name one -m 8222", "", placed},
		{"secret pair", "docker run x serve DB_PASS=hunter2 --api-key hunter2", "contain DB_PASS, --api-key. Arguments are saved as plain text", ""},
		{"secret in a script", "docker run x sh -c 'export PASSWORD=hunter2; run'", "contain a password or token.", ""},
		{"any web port", "docker run -p 8096:8096 jellyfin/jellyfin", "container port 8096 stays private", "Compose"},
		{"web and udp port", "docker run -p 80:80 -p 53:53/udp x", "not copied: 53/UDP. Other services in this application connect to x", "x-hakopod"},
		{"database port", "docker run -p 127.0.0.1:5432:5432 postgres", "not copied: 5432/TCP.", "browser"},
		{"broker port", "docker run -p 9092:9092 apache/kafka", "not copied: 9092/TCP.", "browser"},
		{"two ports", "docker run -p 80:80 -p 443:443 nginx", "not copied: 80/TCP, 443/TCP.", "browser"},
		{"image name changed", "docker run 2fauth/2fauth", `services.fauth: the service name was changed from the image name "2fauth"`, ""},
		{"image name kept", "docker run redis:7", "", "name was changed"},
		{"restart no", "docker run --restart no x", "--restart no is not kept; Hakopod restarts the service whenever it stops", "not needed"},
		{"restart on failure", "docker run --restart=on-failure:3 x", "--restart on-failure:3 is not kept", "not needed"},
		{"last restart", "docker run --restart no --restart always x", "--restart is not needed", "not kept"},
		{"network alias", "docker run --network name=app,alias=db,ip=10.0.0.2 x", "the network alias was left out", ""},
		{"podman alias", "docker run --network app:alias=db x", "the network alias was left out", "fixed IP"},
		{"alias option", "docker run --network app --network-alias db x", "the network alias was left out", "fixed IP"},
		{"foreground", "docker run -d=false x", "-d=false has no effect; services always run in the background", "-d is not needed"},
		{"background", "docker run --detach=true x", "-d is not needed", "no effect"},
	}
	for _, test := range tests {
		t.Run(test.title, func(t *testing.T) {
			result, _, err := importDockerRun(t, test.command, nil)
			if err != nil {
				t.Fatal(err)
			}
			notes := strings.Join(result.Warnings, "\n")
			if !strings.Contains(notes, test.want) || test.reject != "" && strings.Contains(notes, test.reject) || strings.Contains(notes, dockerRunPrivate) {
				t.Fatalf("want %q and not %q in:\n%s", test.want, test.reject, notes)
			}
		})
	}
}

func TestDockerRunPastedCharacters(t *testing.T) {
	// Unicode spaces split words, but stay inside quotes.
	result, _, err := importDockerRun(t, "\ufeffdocker\u00a0run\u2003-e\u202fMODE=a \\\u00a0\n  \u200bx 'a\u00a0b' c\\é😀", nil)
	if s := result.Spec.Services["x"]; err != nil || s.Env["MODE"] != "a" || !slices.Equal(s.Args, []string{"a\u00a0b", "cé😀"}) {
		t.Fatalf("spaces were not split: %q %v", s.Args, err)
	}
	// LinuxServer pages mark lines with an empty command substitution.
	result, _, err = importDockerRun(t, "docker run -d \\\n  -e PASSWORD=hunter2 `#optional` \\\n  -e TZ=Etc/UTC`#optional` \\\n  -p 8443:8443 \\\n  lscr.io/linuxserver/code-server:latest", nil)
	if s := result.Spec.Services["code-server"]; err != nil || s.Env["TZ"] != "Etc/UTC" || len(s.Secrets) != 1 || s.Port != 8443 {
		t.Fatal("optional marks were not ignored", err)
	}
	result, _, err = importDockerRun(t, "docker run --cpus .5 x", nil)
	if err != nil || result.Spec.Services["x"].Resources.CPULimit != "500m" {
		t.Fatal("short CPU fraction refused", err)
	}
}

func TestDockerRunReportsEveryProblem(t *testing.T) {
	_, _, err := importDockerRun(t, "docker run --cap-add NET_ADMIN --ulimit nofile=1 -v /a:/a -v /b:/b -u root --network host -p 1-2:1-2 --privileged -e TOKEN -v /var/run/docker.sock:/s --sysctl hunter2=1 x", nil)
	if err == nil {
		t.Fatal("accepted")
	}
	lines := strings.Split(err.Error(), "\n")
	want := []string{"docker run: 10 parts of this command cannot be imported; these are the first 5", "--privileged: ", "-v: the Docker socket", "--cap-add: ", "--ulimit: ", "-v: folders"}
	if len(lines) != len(want) {
		t.Fatalf("wrong number of lines: %q", lines)
	}
	for i := range want {
		if !strings.HasPrefix(lines[i], want[i]) {
			t.Errorf("line %d: want %q, got %q", i, want[i], lines[i])
		}
	}
	// An unknown option may take a value, so nothing after it can be read safely.
	_, _, err = importDockerRun(t, "docker run --gpus all --made-up hunter2 --privileged x", nil)
	if err == nil || !strings.HasPrefix(err.Error(), "docker run: 2 parts") || !strings.Contains(err.Error(), "\n--gpus: ") || !strings.Contains(err.Error(), "\n--made-up: ") {
		t.Fatal("problems before an unknown option were lost", err)
	}
}

func TestDockerRunSharesExistingVolume(t *testing.T) {
	base, err := Normalize(Application{Name: "shop", Services: map[string]Service{"web": {Image: "nginx", Mounts: []Mount{{Volume: "data", MountPath: "/srv"}}}}, Volumes: map[string]NamedVolume{"data": {SizeGiB: 10}, "spare": {SizeGiB: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := ImportDockerRun("docker run -v data:/data -v spare:/spare -v fresh:/fresh redis", "shop", nil, &base, nil, nil)
	if err != nil || result.Spec.Volumes["data"].SizeGiB != 10 {
		t.Fatal("the existing volume changed", err)
	}
	notes := strings.Join(result.Warnings, "\n")
	for _, want := range []string{"Volume data already exists in this application; it is shared with web", "Volume spare already exists in this application; no other service uses it now", "Volume fresh becomes a new 1 GiB"} {
		if !strings.Contains(notes, want) {
			t.Errorf("missing %q in:\n%s", want, notes)
		}
	}
	if strings.Contains(notes, "Volume data becomes") {
		t.Error("a shared volume is announced as new")
	}
}

// Random pieces must never panic, and an accepted command must keep its words.
func TestDockerRunRandomInput(t *testing.T) {
	pieces := []string{"docker", "run", " ", " ", "\n", "\\", "\\\n", "`", "^\n", "'", "\"", "$", "$(", "${A}", ";", "&&", "#", "=", "-", "--", "`#optional`", "\u00a0", "“", "--network", "-e", "-v", "-p", "A=b", "a:/b", "80", ":", "/", ",", "--mount", "type=volume", "--env-file", "--name", "nginx", "é", "\xff", "\x00", "docker run ", "docker run nginx "}
	random := rand.New(rand.NewSource(1))
	deadline := time.Now().Add(2 * time.Second)
	for i := 0; i < 20000 && time.Now().Before(deadline); i++ {
		var b strings.Builder
		for range random.Intn(14) {
			b.WriteString(pieces[random.Intn(len(pieces))])
		}
		_, _ = ImportDockerRun(b.String(), "", nil, nil, map[string]string{".env": "A=b"}, nil)

		words := []string{}
		for range 1 + random.Intn(4) {
			word := make([]rune, random.Intn(8))
			for j := range word {
				word[j] = []rune("ab $`\"\\;&#^~\n\té:-{")[random.Intn(18)]
			}
			words = append(words, string(word))
		}
		run := "docker run x '" + strings.Join(words, "' '") + "'"
		result, err := ImportDockerRun(run, "", nil, nil, nil, nil)
		if err != nil || !slices.Equal(result.Spec.Services["x"].Args, words) {
			t.Fatalf("%q became %q: %v", run, result.Spec.Services["x"].Args, err)
		}
	}
}
