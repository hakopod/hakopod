package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"k8s.io/apimachinery/pkg/util/validation"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hakopod/hakopod/internal/api"
	"github.com/hakopod/hakopod/internal/backup"
	"github.com/hakopod/hakopod/internal/cluster"
	runtime "github.com/hakopod/hakopod/internal/management"
	"github.com/hakopod/hakopod/internal/nativeacceptance"
	"github.com/hakopod/hakopod/internal/serverlogs"
	"github.com/hakopod/hakopod/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "hakopod-server:", err)
		os.Exit(1)
	}
}
func run() error {
	if len(os.Args) > 1 && os.Args[1] == "actions-workspace-probe" {
		return runActionsWorkspaceProbe(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "access-reset" {
		return runAccessReset()
	}
	if len(os.Args) > 1 && os.Args[1] == "factor-reset" {
		return runFactorReset(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "access-firewall-state" {
		return runAccessFirewallState()
	}
	if len(os.Args) > 1 && os.Args[1] == "access-vpn-report" {
		return runAccessVPNReport()
	}
	if len(os.Args) > 1 && os.Args[1] == "access-vpn-server-report" {
		return runAccessVPNServerReport()
	}
	if len(os.Args) > 1 && os.Args[1] == "access-connector-report" {
		return runAccessConnectorReport()
	}
	if len(os.Args) > 1 && os.Args[1] == "access-agent-report" {
		return runAccessAgentReport(os.Args[2:])
	}
	if err := loadOperatorConfig(); err != nil {
		return err
	}
	deploymentMode, err := cluster.ParseDeploymentMode(os.Getenv("HAKOPOD_DEPLOYMENT_MODE"))
	if err != nil {
		return err
	}
	var processLogs *serverlogs.Buffer
	if deploymentMode == cluster.DeploymentSelfHosted {
		processLogs = serverlogs.New()
		previousLogger := slog.Default()
		defer slog.SetDefault(previousLogger)
		slog.SetDefault(slog.New(slog.NewJSONHandler(io.MultiWriter(os.Stderr, processLogs), nil)))
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(192 << 20)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	_, err = nativeacceptance.Configure(ctx)
	if err != nil {
		return err
	}
	go nativeacceptance.Watch(ctx, stop)
	dbURL, err := secretSetting("HAKOPOD_DATABASE_URL")
	if err != nil {
		return err
	}
	if dbURL == "" {
		return fmt.Errorf("HAKOPOD_DATABASE_URL or HAKOPOD_DATABASE_URL_FILE is required")
	}
	db, err := store.Open(ctx, dbURL)
	if err != nil {
		return fmt.Errorf("connect to PostgreSQL: check HAKOPOD_DATABASE_URL and database health")
	}
	defer db.Close()
	db.ShowcaseEnabled = true
	if err = db.Migrate(ctx); err != nil {
		return fmt.Errorf("database migration failed: %w", err)
	}
	if len(os.Args) > 1 && os.Args[1] == "bootstrap" {
		fs := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
		name := fs.String("name", "operator", "administrator name")
		keyFile := fs.String("key-file", "", "write the one-time bootstrap key to this restricted file")
		if err = fs.Parse(os.Args[2:]); err != nil {
			return err
		}
		if *keyFile == "" {
			return fmt.Errorf("--key-file is required; the bootstrap credential is never printed in logs")
		}
		if err = os.MkdirAll(filepath.Dir(*keyFile), 0700); err != nil {
			return err
		}
		f, err := os.OpenFile(*keyFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		raw, err := db.Bootstrap(ctx, *name)
		if err != nil {
			f.Close()
			os.Remove(*keyFile)
			return err
		}
		_, err = f.WriteString(raw + "\n")
		if err == nil {
			err = f.Sync()
		}
		f.Close()
		if err != nil {
			return fmt.Errorf("bootstrap credential file write failed; recover administrator through PostgreSQL before retrying")
		}
		fmt.Printf("Administrator created. Bootstrap key saved to %s (0600; expires in 7 days).\n", *keyFile)
		return nil
	}
	rollout := 120 * time.Second
	if raw := os.Getenv("HAKOPOD_ROLLOUT_TIMEOUT"); raw != "" {
		rollout, err = time.ParseDuration(raw)
		if err != nil || rollout < 15*time.Second || rollout > 15*time.Minute {
			return fmt.Errorf("HAKOPOD_ROLLOUT_TIMEOUT must be 15s–15m")
		}
	}
	port := 0
	if value := os.Getenv("HAKOPOD_PUBLIC_PORT"); value != "" {
		port, err = strconv.Atoi(value)
		if err != nil || port < 1 || port > 65535 {
			return fmt.Errorf("HAKOPOD_PUBLIC_PORT must be 1–65535")
		}
	}
	domain := os.Getenv("HAKOPOD_APP_DOMAIN")
	httpsPort := 0
	if value := os.Getenv("HAKOPOD_PUBLIC_HTTPS_PORT"); value != "" {
		httpsPort, err = strconv.Atoi(value)
		if err != nil || httpsPort < 1 || httpsPort > 65535 {
			return fmt.Errorf("HAKOPOD_PUBLIC_HTTPS_PORT must be 1–65535")
		}
	}
	if domain == "" || len(domain) > 190 || len(validation.IsDNS1123Subdomain(domain)) > 0 {
		return fmt.Errorf("HAKOPOD_APP_DOMAIN must be an operator-owned DNS domain (local-up configures a development domain)")
	}
	awsIdentities, err := cluster.ReadAWSIdentityBindingsFile(os.Getenv("HAKOPOD_AWS_IDENTITIES_FILE"))
	if err != nil {
		return err
	}
	privateEgress, err := cluster.ReadPrivateEgressBindingsFile(os.Getenv("HAKOPOD_PRIVATE_EGRESS_FILE"))
	if err != nil {
		return err
	}
	containerDaemons, err := cluster.ReadContainerDaemonBindingsFile(os.Getenv("HAKOPOD_CONTAINER_DAEMONS_FILE"))
	if err != nil {
		return err
	}
	runtimeProfiles, err := cluster.ReadRuntimeProfileBindingsFile(os.Getenv("HAKOPOD_RUNTIME_PROFILES_FILE"))
	if err != nil {
		return err
	}
	nodeProfiles, err := cluster.ReadNodeProfileBindingsFile(os.Getenv("HAKOPOD_NODE_PROFILES_FILE"))
	if err != nil {
		return err
	}
	managedActions, err := cluster.ReadManagedActionsFile(os.Getenv("HAKOPOD_MANAGED_ACTIONS_FILE"))
	if err != nil {
		return err
	}
	managedClusterNodes, err := cluster.ReadManagedClusterNodes(os.Getenv("HAKOPOD_MANAGED_CLUSTER_FILE"))
	if err != nil {
		return err
	}
	ingress := env("HAKOPOD_INGRESS_CLASS", "haproxy")
	publicTCPPorts, err := cluster.ParsePublicTCPPorts(os.Getenv("HAKOPOD_PUBLIC_TCP_PORTS"))
	if err != nil {
		return err
	}
	databasePublicPorts, err := cluster.ParseDatabasePublicPorts(os.Getenv("HAKOPOD_DATABASE_PUBLIC_PORTS"))
	if err != nil {
		return err
	}
	kubeOptions := cluster.Options{ManagedClusterNodes: managedClusterNodes, ClickHouseSandbox: os.Getenv("HAKOPOD_CLICKHOUSE_SANDBOX") == "true", ServerlessAddress: os.Getenv("HAKOPOD_SERVERLESS_ADDRESS"), ApprovedDomains: db.ApprovedDomains, CustomHostnames: db.RoutedHostnames, ReadinessProbeImage: os.Getenv("HAKOPOD_READINESS_PROBE_IMAGE"), DeploymentMode: deploymentMode, PublicTCPPorts: publicTCPPorts, DatabasePublicAddress: os.Getenv("HAKOPOD_DATABASE_PUBLIC_ADDRESS"), DatabasePublicDomain: os.Getenv("HAKOPOD_DATABASE_PUBLIC_DOMAIN"), DatabasePublicPorts: databasePublicPorts, DedicatedPublicTCPNode: os.Getenv("HAKOPOD_DEDICATED_TCP_NODE"), AWSIdentityBindings: awsIdentities, PrivateEgressBindings: privateEgress, PrivateEgressSource: db.PrivateEgressBindingConfigs, ContainerDaemonBindings: containerDaemons, ManagedActions: managedActions, AppDomain: domain, IngressClass: ingress, RolloutTimeout: rollout, PublicPort: port, PublicHTTPSPort: httpsPort, TLSIssuer: os.Getenv("HAKOPOD_TLS_ISSUER"), RegistrySecretName: db.RegistrySecretName, RegistryCredentialNames: db.RegistryCredentialNames, VirtualNetworks: db.ResolveVirtualNetworks, SupervisorURL: os.Getenv("HAKOPOD_K3S_SUPERVISOR_URL"), ProxyNamespace: env("HAKOPOD_HAPROXY_NAMESPACE", "haproxy-controller"), ProxyConfigMap: env("HAKOPOD_HAPROXY_CONFIGMAP", "hakopod-ingress-kubernetes-ingress"), ProxyRelease: env("HAKOPOD_HAPROXY_RELEASE", "hakopod-ingress")}
	kubeOptions.RuntimeProfileBindings = runtimeProfiles
	kubeOptions.NodeProfileBindings = nodeProfiles
	kubeOptions.SessionGuardImage = os.Getenv("HAKOPOD_SESSION_GUARD_IMAGE")
	var kube *cluster.Client
	if verified := nativeacceptance.KubernetesConfig(); verified != nil {
		kube, err = cluster.NewWithConfig(verified, kubeOptions)
	} else {
		kube, err = cluster.New(os.Getenv("HAKOPOD_KUBECONFIG"), kubeOptions)
	}
	if err != nil {
		return fmt.Errorf("initialize Kubernetes client: %w", err)
	}
	if err := kube.ValidatePublicTCPInstallation(ctx); err != nil {
		return err
	}
	listen := env("HAKOPOD_LISTEN", "127.0.0.1:8080")
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	cert, key := os.Getenv("HAKOPOD_TLS_CERT"), os.Getenv("HAKOPOD_TLS_KEY")
	if (ip == nil || !ip.IsLoopback()) && cert == "" && os.Getenv("HAKOPOD_TRUST_PROXY") != "true" {
		return fmt.Errorf("non-loopback API requires TLS or explicit HAKOPOD_TRUST_PROXY=true behind an HTTPS reverse proxy")
	}
	if (cert == "") != (key == "") {
		return fmt.Errorf("set both HAKOPOD_TLS_CERT and HAKOPOD_TLS_KEY")
	}
	identityConfig, err := authConfig()
	if err != nil {
		return err
	}
	management := &api.Server{Store: db, Cluster: kube, Auth: identityConfig, ProcessLogs: processLogs}
	if raw := os.Getenv("HAKOPOD_CHECK_PRIVATE_CIDRS"); raw != "" && deploymentMode == cluster.DeploymentManagedCloud {
		slog.Error("HAKOPOD_CHECK_PRIVATE_CIDRS is ignored: site checks reach only public addresses in managed-cloud mode")
	} else if management.CheckPrivateCIDRs, err = api.ParseCheckPrivateCIDRs(raw); err != nil {
		return err
	}
	if err = configureManagedPlatforms(management, os.Getenv("HAKOPOD_MANAGED_PLATFORM_CONFIG_FILE"), identityConfig.EncryptionKey); err != nil {
		return err
	}
	if err = management.ConfigureBuildRegistry(ctx, os.Getenv("HAKOPOD_BUILD_REGISTRY")); err != nil {
		return err
	}
	vitessApprovals, err := backup.ReadVitessBackupApprovals(os.Getenv("HAKOPOD_VITESS_BACKUP_APPROVALS_FILE"))
	if err != nil {
		return err
	}
	var backupTimeout time.Duration
	if raw := os.Getenv("HAKOPOD_BACKUP_TIMEOUT"); raw != "" {
		backupTimeout, err = time.ParseDuration(raw)
		if err != nil || backupTimeout < 5*time.Minute || backupTimeout > 12*time.Hour {
			return fmt.Errorf("HAKOPOD_BACKUP_TIMEOUT must be a duration from 5m to 12h, such as 90m")
		}
	}
	if err = management.ConfigureBackups(api.BackupConfig{Timeout: backupTimeout, VitessApprovals: vitessApprovals, DatabaseURL: dbURL, PGDumpPath: env("HAKOPOD_PG_DUMP_PATH", "pg_dump"), StateDir: env("HAKOPOD_BACKUP_STATE_DIR", "/var/lib/hakopod/backups"), MaxBytes: 8 << 30, ManagedPostgres: os.Getenv("HAKOPOD_MANAGED_POSTGRES") == "true"}); err != nil {
		return err
	}
	var gatewayServer *http.Server
	var gatewayListener net.Listener
	var gatewayDone chan struct{}
	var leaseDone chan struct{}
	var leaseLost error
	if address := os.Getenv("HAKOPOD_SERVERLESS_ADDRESS"); address != "" {
		gatewayListener, err = net.Listen("tcp", env("HAKOPOD_SERVERLESS_LISTEN", address))
		if err != nil {
			return fmt.Errorf("bind serverless activation gateway: %w", err)
		}
		defer gatewayListener.Close()
		lease, e := db.Pool.Acquire(ctx)
		if e != nil {
			return fmt.Errorf("acquire serverless gateway lease: %w", e)
		}
		defer lease.Release()
		var exclusive bool
		if e = lease.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('hakopod.serverless.gateway',0))").Scan(&exclusive); e != nil || !exclusive {
			return fmt.Errorf("another serverless activation gateway already owns this installation")
		}
		defer lease.Conn().Close(context.Background())
		gateway := management.ServerlessGateway()
		gatewayServer = &http.Server{Handler: gateway, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
		gatewayDone = make(chan struct{})
		go func() { defer close(gatewayDone); gateway.Run(ctx) }()
		leaseDone = make(chan struct{})
		go func() {
			defer close(leaseDone)
			if leaseLost = watchLease(ctx, 5*time.Second, lease.Conn().Ping); leaseLost != nil {
				slog.Error("Serverless gateway lease lost; stopping management process")
				stop()
			}
		}()
	}
	handler, wait := runtime.Start(ctx, management, domain, rollout)
	srv := &http.Server{Addr: listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	serverErr := make(chan error, 2)
	if gatewayServer != nil {
		go func() { serverErr <- gatewayServer.Serve(gatewayListener) }()
	}
	go func() {
		if cert != "" {
			serverErr <- srv.ListenAndServeTLS(cert, key)
		} else {
			serverErr <- srv.ListenAndServe()
		}
	}()
	slog.Info("Hakopod management API ready", "listen", listen, "workers", 2, "memory_target", "192MiB")
	select {
	case <-ctx.Done():
	case err = <-serverErr:
		stop()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	management.CloseTerminals()
	_ = srv.Shutdown(shutdownCtx)
	if gatewayServer != nil {
		_ = gatewayServer.Shutdown(shutdownCtx)
	}
	wait()
	if gatewayDone != nil {
		<-gatewayDone
		<-leaseDone
	}
	if leaseLost != nil {
		return leaseLost
	}
	if err != nil && !strings.Contains(err.Error(), "Server closed") {
		return err
	}
	return nil
}

// watchLease returns an error when the connection that holds the serverless
// gateway lease stops answering, and nil at a normal shutdown. The process must
// then end with a failure, because systemd restarts it only on failure.
func watchLease(ctx context.Context, interval time.Duration, ping func(context.Context) error) error {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := ping(bounded)
			cancel()
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				return fmt.Errorf("serverless gateway lease lost: %w", err)
			}
		}
	}
}

func env(k, fallback string) string {
	if value := os.Getenv(k); value != "" {
		return value
	}
	return fallback
}
