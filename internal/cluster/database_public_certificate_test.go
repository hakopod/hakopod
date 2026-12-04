package cluster

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/database"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
)

// Test-only stand-in for an ACME chain: leaf, intermediate and a trusted root.
func publicCertificateTestChain(t *testing.T, host string) ([]byte, *x509.CertPool) {
	t.Helper()
	now := time.Now()
	rootKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	rootTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test Root"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(48 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	rootRaw, err := x509.CreateCertificate(rand.Reader, rootTemplate, rootTemplate, &rootKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := x509.ParseCertificate(rootRaw)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafRaw, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}, root, &leafKey.PublicKey, rootKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(root)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafRaw}), pool
}

func publicCertificateFixture(t *testing.T) (*Client, database.Resource, database.PublicEndpoint) {
	t.Helper()
	d := database.Resource{ID: "0123456789abcdef0123456789abcdef", Revision: 3, Spec: database.Spec{Engine: "postgresql", TLS: &database.TLSConfig{Mode: "required"}}}
	endpoint := database.PublicEndpoint{ID: "fedcba9876543210fedcba9876543210", Revision: 2, Spec: database.PublicEndpointSpec{Purpose: "read_write", SourceCIDRs: []string{"192.0.2.0/24"}, MaxConnections: 16, Certificate: database.PublicEndpointCertificatePublic}, Allocation: database.PublicEndpointAllocation{ID: "allocation", Host: "database-25432.db.example.test", Address: "192.0.2.10", Port: 25432}}
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: DatabaseNamespace(d.ID), UID: "namespace-uid", Labels: map[string]string{managedBy: "hakopod", databaseOwner: d.ID}}}
	cluster := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster", "metadata": map[string]any{"name": "database", "namespace": namespace.Name, "uid": "cluster-uid", "labels": map[string]any{managedBy: "hakopod", databaseOwner: d.ID}}}}
	issuer := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "cert-manager.io/v1", "kind": "ClusterIssuer", "metadata": map[string]any{"name": "hakopod-acme", "generation": int64(1)}, "spec": map[string]any{"acme": map[string]any{"server": "https://acme-v02.api.letsencrypt.org/directory"}}, "status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}}}}}
	dynamic := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{certificateResource: "CertificateList", databasePoolerResource: "PoolerList", pgDatabaseResource: "ClusterList", clusterIssuerResource: "ClusterIssuerList"}, cluster, issuer)
	c := &Client{kube: kubefake.NewClientset(namespace), dynamic: dynamic, options: Options{TLSIssuer: "hakopod-acme", ProxyNamespace: "haproxy-controller", ProxyRelease: "hakopod-ingress"}}
	return c, d, endpoint
}

func TestDatabasePublicCertificateIssuesServesReloadsAndRemoves(t *testing.T) {
	ctx, before := context.Background(), func() error { return nil }
	c, d, endpoint := publicCertificateFixture(t)
	ns, name := DatabaseNamespace(d.ID), "database-public-tls-rw"
	chain, roots := publicCertificateTestChain(t, endpoint.Allocation.Host)
	databasePublicCertificateRoots = roots
	t.Cleanup(func() { databasePublicCertificateRoots = nil })

	err := c.ReconcileDatabasePublicEndpointCertificate(ctx, d, endpoint, true, before)
	if err == nil || !strings.Contains(err.Error(), "waiting for cert-manager") {
		t.Fatal("certificate request did not wait for issuance", err)
	}
	if _, err = c.kube.NetworkingV1().NetworkPolicies(ns).Get(ctx, databasePublicCertificateChallengePolicy, metav1.GetOptions{}); err != nil {
		t.Fatal("HTTP-01 solver policy is missing", err)
	}
	certificate, err := c.dynamic.Resource(certificateResource).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dnsNames, _, _ := unstructured.NestedStringSlice(certificate.Object, "spec", "dnsNames")
	issuer, _, _ := unstructured.NestedString(certificate.Object, "spec", "issuerRef", "name")
	reload, _, _ := unstructured.NestedString(certificate.Object, "spec", "secretTemplate", "labels", "cnpg.io/reload")
	if len(dnsNames) != 1 || dnsNames[0] != endpoint.Allocation.Host || issuer != "hakopod-acme" || reload != "true" {
		t.Fatal("certificate request does not name the endpoint, issuer and reload label", dnsNames, issuer, reload)
	}

	// cert-manager reports the certificate ready and writes the Secret.
	certificate.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	if _, err = c.dynamic.Resource(certificateResource).Namespace(ns).Update(ctx, certificate, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	labels := databasePublicCertificateLabels(d, "read_write")
	labels["cnpg.io/reload"] = "true"
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels, ResourceVersion: "41"}, Type: corev1.SecretTypeTLS, Data: map[string][]byte{corev1.TLSCertKey: chain, corev1.TLSPrivateKeyKey: []byte("key")}}
	if _, err = c.kube.CoreV1().Secrets(ns).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	err = c.ReconcileDatabasePublicEndpointCertificate(ctx, d, endpoint, true, before)
	if err == nil || !strings.Contains(err.Error(), "PgBouncer to start") {
		t.Fatal("PgBouncer was not created after issuance", err)
	}
	pooler, err := c.dynamic.Resource(databasePoolerResource).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	clientTLS, _, _ := unstructured.NestedString(pooler.Object, "spec", "pgbouncer", "clientTLSSecret", "name")
	mode, _, _ := unstructured.NestedString(pooler.Object, "spec", "pgbouncer", "poolMode")
	poolerType, _, _ := unstructured.NestedString(pooler.Object, "spec", "type")
	_, serverTLS, _ := unstructured.NestedFieldNoCopy(pooler.Object, "spec", "pgbouncer", "serverTLSSecret")
	_, authQuery, _ := unstructured.NestedFieldNoCopy(pooler.Object, "spec", "pgbouncer", "authQuerySecret")
	serviceOwner, _, _ := unstructured.NestedString(pooler.Object, "spec", "serviceTemplate", "metadata", "labels", databaseOwner)
	hba, _, _ := unstructured.NestedStringSlice(pooler.Object, "spec", "pgbouncer", "pg_hba")
	// CloudNativePG's admission webhook rejects any PgBouncer parameter outside
	// its allow-list (v1.30.1 internal/webhook/v1/pooler_webhook.go).
	parameters, _, _ := unstructured.NestedMap(pooler.Object, "spec", "pgbouncer", "parameters")
	for parameter := range parameters {
		if !cnpgAllowedPgBouncerParameters[parameter] {
			t.Fatal("PgBouncer parameter is reserved by CloudNativePG", parameter)
		}
	}
	// Rules match first-to-last: every superuser, replication and CloudNativePG
	// role is refused before the database's password rule, which a passwordless
	// role could otherwise pass with a guessed password.
	if strings.Join(hba, "\n") != "host all postgres all reject\nhost all streaming_replica all reject\nhost all cnpg_pooler_pgbouncer all reject\nhost all cnpg_metrics_exporter all reject\nhostssl app all all scram-sha-256\nhost all all all reject" {
		t.Fatal("PgBouncer must admit password roles to the database only and refuse superuser and replication roles", hba)
	}
	if clientTLS != name || mode != "session" || poolerType != "rw" || serverTLS || authQuery || serviceOwner != d.ID {
		t.Fatal("PgBouncer does not present the public certificate while keeping the automatic database integration", clientTLS, mode, poolerType, serverTLS, authQuery, serviceOwner)
	}

	// The Pooler has not yet loaded the Secret version, so the route stays closed.
	err = c.ReconcileDatabasePublicEndpointCertificate(ctx, d, endpoint, true, before)
	if err == nil || !strings.Contains(err.Error(), "load the current certificate") {
		t.Fatal("route opened before PgBouncer loaded the certificate", err)
	}
	pooler.SetUID("pooler-uid")
	// The API server adds CRD defaults; they must not cause endless updates.
	if err = unstructured.SetNestedField(pooler.Object, false, "spec", "pgbouncer", "paused"); err != nil {
		t.Fatal(err)
	}
	pooler.Object["status"] = map[string]any{"secrets": map[string]any{"clientTLS": map[string]any{"name": name, "version": "41"}}}
	if _, err = c.dynamic.Resource(databasePoolerResource).Namespace(ns).Update(ctx, pooler, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	replicas := int32(1)
	deployment := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Generation: 1, OwnerReferences: []metav1.OwnerReference{{APIVersion: "postgresql.cnpg.io/v1", Kind: "Pooler", Name: name, UID: "pooler-uid"}}}, Spec: appsv1.DeploymentSpec{Replicas: &replicas}, Status: appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1}}
	if _, err = c.kube.AppsV1().Deployments(ns).Create(ctx, deployment, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err = c.ReconcileDatabasePublicEndpointCertificate(ctx, d, endpoint, true, before); err != nil {
		t.Fatal("issued and loaded public certificate was not accepted", err)
	}
	listed, err := c.DatabasePublicCertificates(ctx, d)
	if err != nil || len(listed) != 1 || listed[0].Purpose != "read_write" || listed[0].Trust != "system" || listed[0].DNSNames[0] != endpoint.Allocation.Host {
		t.Fatal("trust listing does not report the public certificate", listed, err)
	}

	// A renewal changes the Secret; PgBouncer must report the new version.
	secret.ResourceVersion = "42"
	if _, err = c.kube.CoreV1().Secrets(ns).Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err = c.ReconcileDatabasePublicEndpointCertificate(ctx, d, endpoint, true, before); err == nil || !strings.Contains(err.Error(), "load the current certificate") {
		t.Fatal("renewed certificate was accepted before PgBouncer reloaded it", err)
	}

	// A certificate that is not publicly trusted never passes.
	databasePublicCertificateRoots = nil
	if err = c.ReconcileDatabasePublicEndpointCertificate(ctx, d, endpoint, true, before); err == nil || !strings.Contains(err.Error(), "not publicly trusted") {
		t.Fatal("privately issued certificate passed as publicly trusted", err)
	}
	listed, _ = c.DatabasePublicCertificates(ctx, d)
	if len(listed) != 1 || listed[0].Trust != "unverified" || listed[0].Message == "" {
		t.Fatal("trust listing hid an unverified certificate", listed)
	}

	// Revocation, or switching back to the database identity, removes all three.
	if err = c.ReconcileDatabasePublicEndpointCertificate(ctx, d, endpoint, false, before); err != nil {
		t.Fatal(err)
	}
	if _, err = c.dynamic.Resource(databasePoolerResource).Namespace(ns).Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatal("PgBouncer survived removal", err)
	}
	if _, err = c.dynamic.Resource(certificateResource).Namespace(ns).Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatal("Certificate survived removal", err)
	}
	if _, err = c.kube.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatal("certificate key Secret survived removal", err)
	}
}

func TestDatabasePublicCertificateRefusesStagingIssuerAndForeignObjects(t *testing.T) {
	ctx, before := context.Background(), func() error { return nil }
	c, d, endpoint := publicCertificateFixture(t)
	issuer, err := c.dynamic.Resource(clusterIssuerResource).Get(ctx, "hakopod-acme", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err = unstructured.SetNestedField(issuer.Object, "https://acme-staging-v02.api.letsencrypt.org/directory", "spec", "acme", "server"); err != nil {
		t.Fatal(err)
	}
	if _, err = c.dynamic.Resource(clusterIssuerResource).Update(ctx, issuer, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err = c.ReconcileDatabasePublicEndpointCertificate(ctx, d, endpoint, true, before); err == nil || !strings.Contains(err.Error(), "production ACME") {
		t.Fatal("staging issuer was accepted", err)
	}
	ns := DatabaseNamespace(d.ID)
	foreign := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "database-public-tls-rw", Namespace: ns}}
	if _, err = c.kube.CoreV1().Secrets(ns).Create(ctx, foreign, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err = c.ReconcileDatabasePublicEndpointCertificate(ctx, d, endpoint, false, before); err == nil || !strings.Contains(err.Error(), "ownership") {
		t.Fatal("removal deleted a Secret Hakopod does not own", err)
	}
	c.options.TLSIssuer = ""
	if capabilities := c.DatabasePublicEndpointCapabilities(d.Spec); capabilities.PublicCertificate.Available {
		t.Fatal("public certificates offered without an installation issuer")
	}
}

// cnpgAllowedPgBouncerParameters copies CloudNativePG v1.30.1's PgBouncer
// parameter allow-list; anything else is refused at admission.
var cnpgAllowedPgBouncerParameters = map[string]bool{"application_name_add_host": true, "auth_type": true, "auth_user": true, "autodb_idle_timeout": true, "cancel_wait_timeout": true, "client_idle_timeout": true, "client_login_timeout": true, "client_tls_ciphers": true, "client_tls_sslmode": true, "client_tls13_ciphers": true, "default_pool_size": true, "disable_pqexec": true, "dns_max_ttl": true, "dns_nxdomain_ttl": true, "idle_transaction_timeout": true, "ignore_startup_parameters": true, "listen_backlog": true, "log_connections": true, "log_disconnections": true, "log_pooler_errors": true, "log_stats": true, "max_client_conn": true, "max_db_connections": true, "max_packet_size": true, "max_prepared_statements": true, "max_user_connections": true, "min_pool_size": true, "pkt_buf": true, "query_timeout": true, "query_wait_timeout": true, "reserve_pool_size": true, "reserve_pool_timeout": true, "sbuf_loopcnt": true, "server_check_delay": true, "server_check_query": true, "server_connect_timeout": true, "server_fast_close": true, "server_idle_timeout": true, "server_lifetime": true, "server_login_retry": true, "server_reset_query": true, "server_reset_query_always": true, "server_round_robin": true, "server_tls_ciphers": true, "server_tls13_ciphers": true, "server_tls_protocols": true, "server_tls_sslmode": true, "stats_period": true, "suspend_timeout": true, "tcp_defer_accept": true, "tcp_socket_buffer": true, "tcp_keepalive": true, "tcp_keepcnt": true, "tcp_keepidle": true, "tcp_keepintvl": true, "tcp_user_timeout": true, "track_extra_parameters": true, "verbose": true}
