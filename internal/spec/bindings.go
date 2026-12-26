package spec

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Binding derives a private service URL at deployment time. Only references
// enter revisions; resolved credentials remain in application-scoped Secrets.
type Binding struct {
	ExternalDatabase         string     `json:"external_database,omitempty" toml:"external_database"`
	ExternalDatabaseRevision int64      `json:"external_database_revision,omitempty" toml:"external_database_revision"`
	ManagedDatabase          string     `json:"managed_database,omitempty" toml:"managed_database"`
	Endpoint                 string     `json:"endpoint,omitempty" toml:"endpoint"`
	ClusterAware             bool       `json:"cluster_aware,omitempty" toml:"cluster_aware"`
	Service                  string     `json:"service,omitempty" toml:"service"`
	Protocol                 string     `json:"protocol,omitempty" toml:"protocol"`
	Database                 string     `json:"database,omitempty" toml:"database"`
	Username                 string     `json:"username,omitempty" toml:"username"`
	Password                 *SecretRef `json:"password,omitempty" toml:"password"`
	SSLMode                  string     `json:"ssl_mode,omitempty" toml:"ssl_mode"`
	// ModelGateway is "url" or "key"; Models lists the gateway names a key may call.
	ModelGateway string   `json:"model_gateway,omitempty" toml:"model_gateway"`
	Models       []string `json:"models,omitempty" toml:"models"`
}

func BindingSecretKey(name string) string { return "__binding_" + name }

func validateBindings(app Application) error {
	for name, s := range app.Services {
		if err := validateDatabaseClientProfiles(app, name, s); err != nil {
			return err
		}
		if len(s.Bindings) > 16 {
			return fmt.Errorf("services.%s.bindings: at most 16 bindings", name)
		}
		for key, b := range s.Bindings {
			if !envPattern.MatchString(key) || len(key) > 128 {
				return fmt.Errorf("services.%s.bindings: use valid environment names", name)
			}
			if _, ok := s.Env[key]; ok {
				return fmt.Errorf("services.%s.bindings.%s: environment name is already defined", name, key)
			}
			if _, ok := s.Secrets[key]; ok {
				return fmt.Errorf("services.%s.bindings.%s: secret environment name is already defined", name, key)
			}
			if _, ok := s.Secrets[BindingSecretKey(key)]; ok {
				return fmt.Errorf("services.%s.bindings: reserved secret key collision", name)
			}
			if b.ModelGateway != "" || len(b.Models) > 0 {
				if err := normalizeModelBinding(&b); err != nil {
					return fmt.Errorf("services.%s.bindings.%s: %w", name, key, err)
				}
				s.Bindings[key] = b
				continue
			}
			if b.ExternalDatabase != "" {
				if err := validateExternalDatabaseBinding(app, s, b); err != nil {
					return err
				}
				continue
			}
			if b.ExternalDatabaseRevision != 0 {
				return fmt.Errorf("external_database_revision requires an external database")
			}
			if b.ManagedDatabase != "" {
				if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(b.ManagedDatabase) || b.Service != "" {
					return fmt.Errorf("managed database bindings require a database ID without a service target")
				}
				if b.Protocol != "postgres" && b.Protocol != "redis" && b.Protocol != "mysql" && b.Protocol != "mongodb" && b.Protocol != "clickhouse" && b.Protocol != "oracle" {
					return fmt.Errorf("managed database protocol must be postgres, mysql, redis, mongodb, clickhouse or oracle")
				}
				if b.Endpoint != "read_write" && b.Endpoint != "read_only" && b.Endpoint != "cluster" && b.Endpoint != "pooled_read_write" && b.Endpoint != "pooled_read_only" && b.Endpoint != "mysql" && b.Endpoint != "postgresql" {
					return fmt.Errorf("choose a managed database endpoint")
				}
				if b.Protocol == "postgres" && (b.Endpoint == "cluster" || b.Endpoint == "mysql" || b.ClusterAware) || b.Protocol == "redis" && (b.Endpoint != "read_write" && b.Endpoint != "cluster" || (b.Endpoint == "cluster") != b.ClusterAware) {
					return fmt.Errorf("database endpoint and cluster-aware acknowledgement do not match the protocol")
				}
				if b.Protocol == "mysql" && (b.ClusterAware || b.Endpoint != "read_write" && b.Endpoint != "read_only" && b.Endpoint != "mysql") {
					return fmt.Errorf("MySQL bindings require a write or replica route")
				}
				if b.Protocol == "mongodb" && (b.Endpoint != "cluster" || !b.ClusterAware) {
					return fmt.Errorf("MongoDB bindings require the replica set endpoint and a compatible driver")
				}
				if b.Protocol == "clickhouse" && (b.Endpoint != "read_write" && b.Endpoint != "cluster" || (b.Endpoint == "cluster") != b.ClusterAware) {
					return fmt.Errorf("ClickHouse bindings require a write or cluster endpoint with matching acknowledgement")
				}
				if b.Protocol == "oracle" && (b.Endpoint != "read_write" || b.ClusterAware) {
					return fmt.Errorf("Oracle Free bindings require the primary TCPS endpoint")
				}
				if err := b.ValidateManagedOptions(); err != nil {
					return fmt.Errorf("services.%s.bindings.%s: %w", name, key, err)
				}
				continue
			}
			if b.SSLMode != "" {
				return fmt.Errorf("ssl_mode requires a managed database")
			}
			if b.Endpoint != "" || b.ClusterAware {
				return fmt.Errorf("endpoint and cluster_aware require a managed database")
			}
			target, ok := app.Services[b.Service]
			if !ok || target.Job != nil || target.Port == 0 || !AllowsPeer(app, name, b.Service) {
				return fmt.Errorf("services.%s.bindings.%s: target must be a reachable private service with a primary port", name, key)
			}
			if len(b.Database) > 64 || strings.ContainsAny(b.Database, "/\\?#\x00\r\n") || len(b.Username) > 64 || strings.ContainsAny(b.Username, "\x00\r\n") {
				return fmt.Errorf("services.%s.bindings.%s: invalid database or username", name, key)
			}
			switch b.Protocol {
			case "http":
				if b.Password != nil || b.Username != "" || b.Database != "" {
					return fmt.Errorf("http bindings cannot contain database credentials")
				}
			case "postgres", "mysql", "redis", "amqp":
				if b.Password == nil || !b.Password.Valid() {
					return fmt.Errorf("services.%s.bindings.%s: a scoped password reference is required", name, key)
				}
				if b.Protocol != "redis" && (b.Database == "" || b.Username == "") {
					return fmt.Errorf("database bindings require database and username")
				}
				if b.Protocol == "redis" && b.Database != "" {
					n, err := strconv.Atoi(b.Database)
					if err != nil || n < 0 || n > 15 {
						return fmt.Errorf("redis binding database must be 0–15")
					}
				}
			default:
				return fmt.Errorf("services.%s.bindings.%s.protocol: choose http, postgres, mysql, redis or amqp", name, key)
			}
		}
	}
	return nil
}

func BindingURL(b Binding, target Service, password []byte) string {
	u := url.URL{Scheme: b.Protocol, Host: net.JoinHostPort(b.Service, strconv.Itoa(int(target.Port)))}
	if b.Database != "" {
		u.Path = "/" + b.Database
	}
	if b.Password != nil {
		u.User = url.UserPassword(b.Username, string(password))
	}
	return u.String()
}
