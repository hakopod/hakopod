package cluster

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/database"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// A public certificate for a PostgreSQL public endpoint is served by a
// dedicated CloudNativePG Pooler. PostgreSQL negotiates TLS inside its own
// protocol, so HAProxy cannot swap the certificate, and replacing the database
// server certificate would break applications that verify the private
// in-cluster identity. The Pooler presents the cert-manager certificate to
// clients and keeps CloudNativePG's automatic integration (auth query and
// verified server TLS with the cluster's own certificates) toward PostgreSQL.

const databasePublicCertificateLabel = "hakopod.io/database-public-certificate"
const databasePublicCertificateChallengePolicy = "hakopod-acme-http01"

// databasePublicCertificateRoots is nil in production, which selects the
// system trust store. Tests replace it with a test root.
var databasePublicCertificateRoots *x509.CertPool

var clusterIssuerResource = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "clusterissuers"}

func databasePublicCertificateLabels(d database.Resource, purpose string) map[string]string {
	labels := databaseLabels(d)
	labels[databasePublicCertificateLabel] = purpose
	// The pooler label keeps these pods out of database member inventory.
	labels[databasePoolerLabel] = "public-" + purpose
	return labels
}

func databasePublicCertificateOwned(object metav1.Object, d database.Resource, purpose string) bool {
	labels := object.GetLabels()
	return object.GetDeletionTimestamp() == nil && object.GetNamespace() == DatabaseNamespace(d.ID) && object.GetName() == database.PublicCertificatePoolerName(purpose) && labels[managedBy] == "hakopod" && labels[databaseOwner] == d.ID && labels[databasePublicCertificateLabel] == purpose
}

// VerifyDatabasePublicCertificateIssuer checks that the installation's default
// ClusterIssuer is ready and issues publicly trusted certificates.
func (c *Client) VerifyDatabasePublicCertificateIssuer(ctx context.Context) (string, error) {
	name := c.options.TLSIssuer
	if !issuerNameValid(name) {
		return "", fmt.Errorf("the installation has no default ACME certificate issuer")
	}
	var document issuerDocument
	object, err := c.dynamic.Resource(clusterIssuerResource).Get(ctx, name, metav1.GetOptions{})
	if err == nil {
		var raw []byte
		if raw, err = json.Marshal(object.Object); err == nil {
			err = json.Unmarshal(raw, &document)
		}
	}
	if err != nil {
		return "", fmt.Errorf("the installation certificate issuer %s is unavailable", name)
	}
	view := issuerView(document)
	if !view.Ready {
		return "", fmt.Errorf("the installation certificate issuer %s is not ready", name)
	}
	if !TLSIssuerProduction(view.Server) {
		return "", fmt.Errorf("the installation certificate issuer %s does not use a production ACME directory, so its certificates are not publicly trusted", name)
	}
	return name, nil
}

func (c *Client) databasePublicCertificatePoolerObject(ctx context.Context, d database.Resource, endpoint database.PublicEndpoint, route database.PublicEndpointRoute, owner string) (*unstructured.Unstructured, error) {
	purpose := endpoint.Spec.Purpose
	name := database.PublicCertificatePoolerName(purpose)
	labels := map[string]any{}
	for key, value := range databasePublicCertificateLabels(d, purpose) {
		labels[key] = value
	}
	resources := map[string]any{"cpu": database.PoolerCPU, "memory": database.PoolerMemory}
	pod := map[string]any{"containers": []any{map[string]any{"name": "pgbouncer", "image": databasePoolerImage, "resources": map[string]any{"requests": resources, "limits": resources}, "securityContext": map[string]any{"allowPrivilegeEscalation": false, "runAsNonRoot": true, "readOnlyRootFilesystem": true, "capabilities": map[string]any{"drop": []any{"ALL"}}}}}}
	policy, err := c.databasePolicy(ctx, d)
	if err != nil {
		return nil, err
	}
	nodes := d.Spec.Placement.NodeNames
	if policy != nil {
		pod["runtimeClassName"] = policy.RuntimeClass
		pod["nodeSelector"] = map[string]any{"hakopod.com/pool": policy.Pool, DatabaseDefaultRuntimeLabel: policy.RuntimeClass}
		pod["tolerations"] = []any{map[string]any{"key": "hakopod.com/pool", "operator": "Equal", "value": policy.Pool, "effect": "NoSchedule"}}
		if len(nodes) == 0 {
			nodes = policy.nodes()
		}
	}
	if len(nodes) > 0 {
		terms := []any{}
		for _, node := range nodes {
			terms = append(terms, map[string]any{"matchFields": []any{map[string]any{"key": "metadata.name", "operator": "In", "values": []any{node}}}})
		}
		pod["affinity"] = map[string]any{"nodeAffinity": map[string]any{"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{"nodeSelectorTerms": terms}}}
	}
	mode, connections := "session", strconv.Itoa(endpoint.Spec.MaxConnections)
	if route.Pooled && d.Spec.Pooling != nil {
		mode = d.Spec.Pooling.Mode
	}
	poolerType := "rw"
	if route.ReadOnly {
		poolerType = "ro"
	}
	// Session mode with one server connection per client keeps direct-route
	// semantics; the endpoint's reviewed connection cap bounds both sides.
	parameters := map[string]any{"client_tls_sslmode": "require", "server_tls_sslmode": "verify-full", "server_tls_protocols": "tlsv1.2,tlsv1.3", "max_client_conn": connections, "default_pool_size": connections, "max_db_connections": connections, "max_user_connections": connections, "query_wait_timeout": "30", "server_connect_timeout": "5", "server_idle_timeout": "10", "server_lifetime": "3600", "client_login_timeout": "10", "log_connections": "0", "log_disconnections": "0", "log_pooler_errors": "0", "max_prepared_statements": "100"}
	// ponytail: one PgBouncer instance; a restart briefly interrupts only this
	// public route. Raise instances with an anti-affinity rule if it matters.
	spec := map[string]any{
		"cluster": map[string]any{"name": "database"}, "type": poolerType, "instances": int64(1),
		"pgbouncer": map[string]any{"image": databasePoolerImage, "poolMode": mode, "parameters": parameters, "pg_hba": databasePublicCertificateHBA(d.Spec.LogicalDatabase()), "clientTLSSecret": map[string]any{"name": name}},
		"template":  map[string]any{"metadata": map[string]any{"labels": labels}, "spec": pod},
		// CloudNativePG copies only template labels to its Service.
		"serviceTemplate": map[string]any{"metadata": map[string]any{"labels": labels}},
	}
	object := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "postgresql.cnpg.io/v1", "kind": "Pooler", "metadata": map[string]any{"name": name, "namespace": DatabaseNamespace(d.ID), "labels": labels, "annotations": map[string]any{"hakopod.io/database-endpoint-revision": strconv.FormatInt(endpoint.Revision, 10)}, "ownerReferences": []any{map[string]any{"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster", "name": "database", "uid": owner}}}, "spec": spec}}
	return object, nil
}

func (c *Client) databasePublicCertificateChallengePolicy(d database.Resource) *networkingv1.NetworkPolicy {
	port := intstr.FromInt32(8089)
	tcp := corev1.ProtocolTCP
	haproxy := networkingv1.NetworkPolicyPeer{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": c.options.ProxyNamespace}}, PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "kubernetes-ingress", "app.kubernetes.io/instance": c.options.ProxyRelease}}}
	return &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: databasePublicCertificateChallengePolicy, Namespace: DatabaseNamespace(d.ID), Labels: databaseLabels(d)}, Spec: networkingv1.NetworkPolicySpec{PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"acme.cert-manager.io/http01-solver": "true"}}, PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}, Ingress: []networkingv1.NetworkPolicyIngressRule{{From: []networkingv1.NetworkPolicyPeer{haproxy}, Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &port}}}}}}
}

// The database policy denies everything not listed, so the HTTP-01 solver pod
// cert-manager starts in the database namespace needs this ingress rule.
func (c *Client) applyDatabasePublicCertificateChallengePolicy(ctx context.Context, d database.Resource, before func() error) error {
	policy := c.databasePublicCertificateChallengePolicy(d)
	api := c.kube.NetworkingV1().NetworkPolicies(policy.Namespace)
	current, err := api.Get(ctx, policy.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if err = before(); err != nil {
			return err
		}
		_, err = api.Create(ctx, policy, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	if current.Labels[databaseOwner] != d.ID || current.Labels[managedBy] != "hakopod" {
		return fmt.Errorf("database certificate challenge policy ownership changed")
	}
	if reflect.DeepEqual(current.Spec, policy.Spec) {
		return nil
	}
	if err = before(); err != nil {
		return err
	}
	current.Spec = policy.Spec
	_, err = api.Update(ctx, current, metav1.UpdateOptions{})
	return err
}

func certificateReady(object *unstructured.Unstructured) (bool, string) {
	conditions, _, _ := unstructured.NestedSlice(object.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, _ := raw.(map[string]any)
		if condition["type"] != "Ready" {
			continue
		}
		message, _ := condition["message"].(string)
		return condition["status"] == "True", message
	}
	return false, "cert-manager has not reported the certificate yet"
}

// ReconcileDatabasePublicEndpointCertificate converges the public certificate
// and its PgBouncer for one endpoint while the public route is closed. With
// present false, or an endpoint that uses the database identity, it removes
// them. It returns an error until the certificate is issued, publicly trusted
// for every endpoint hostname and loaded by a ready PgBouncer.
func (c *Client) ReconcileDatabasePublicEndpointCertificate(ctx context.Context, d database.Resource, endpoint database.PublicEndpoint, present bool, before func() error) error {
	purpose := endpoint.Spec.Purpose
	name := database.PublicCertificatePoolerName(purpose)
	if d.Spec.Engine != "postgresql" || name == "" {
		if present && endpoint.Spec.Certificate == database.PublicEndpointCertificatePublic {
			return fmt.Errorf("publicly trusted certificates are available only for PostgreSQL public endpoints")
		}
		return nil
	}
	ns, err := c.kube.CoreV1().Namespaces().Get(ctx, DatabaseNamespace(d.ID), metav1.GetOptions{})
	if err != nil || ns.UID == "" || ns.Labels[databaseOwner] != d.ID || ns.Labels[managedBy] != "hakopod" {
		return fmt.Errorf("database certificate namespace ownership changed")
	}
	if !present || endpoint.Spec.Certificate != database.PublicEndpointCertificatePublic {
		return c.removeDatabasePublicCertificate(ctx, d, purpose, before)
	}
	cluster, err := c.dynamic.Resource(pgDatabaseResource).Namespace(ns.Name).Get(ctx, "database", metav1.GetOptions{})
	if err != nil || cluster.GetUID() == "" || cluster.GetLabels()[databaseOwner] != d.ID || cluster.GetLabels()[managedBy] != "hakopod" {
		return fmt.Errorf("database certificate controller ownership changed")
	}
	route, err := databasePublicEndpointBackendFor(d, endpoint.Spec)
	if err != nil {
		return err
	}
	hosts, err := database.PublicEndpointAllocationNames(endpoint)
	if err != nil {
		return err
	}
	issuer, err := c.VerifyDatabasePublicCertificateIssuer(ctx)
	if err != nil {
		return err
	}
	if err = c.applyDatabasePublicCertificateChallengePolicy(ctx, d, before); err != nil {
		return err
	}
	labels := map[string]any{}
	for key, value := range databasePublicCertificateLabels(d, purpose) {
		labels[key] = value
	}
	secretLabels := map[string]any{"cnpg.io/reload": "true"}
	for key, value := range labels {
		secretLabels[key] = value
	}
	dnsNames := make([]any, 0, len(hosts))
	for _, host := range hosts {
		dnsNames = append(dnsNames, host)
	}
	desired := map[string]any{
		"secretName": name, "dnsNames": dnsNames,
		"issuerRef":  map[string]any{"name": issuer, "kind": "ClusterIssuer", "group": "cert-manager.io"},
		"privateKey": map[string]any{"algorithm": "ECDSA", "size": int64(256), "rotationPolicy": "Always"},
		"usages":     []any{"server auth", "digital signature"},
		// CloudNativePG reloads PgBouncer only for Secrets with this label.
		"secretTemplate": map[string]any{"labels": secretLabels},
	}
	certificates := c.dynamic.Resource(certificateResource).Namespace(ns.Name)
	certificate, err := certificates.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if err = before(); err != nil {
			return err
		}
		object := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "cert-manager.io/v1", "kind": "Certificate", "metadata": map[string]any{"name": name, "namespace": ns.Name, "labels": labels, "ownerReferences": []any{map[string]any{"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster", "name": "database", "uid": string(cluster.GetUID())}}}, "spec": desired}}
		if _, err = certificates.Create(ctx, object, metav1.CreateOptions{}); err != nil {
			return err
		}
		return fmt.Errorf("waiting for cert-manager to issue the public certificate for %s", strings.Join(hosts, ", "))
	}
	if err != nil {
		return err
	}
	if !databasePublicCertificateOwned(certificate, d, purpose) {
		return fmt.Errorf("database public certificate ownership changed")
	}
	updated := certificate.DeepCopy()
	if spec, _ := updated.Object["spec"].(map[string]any); spec != nil {
		overlayDatabaseFields(spec, desired)
	} else {
		updated.Object["spec"] = desired
	}
	if !reflect.DeepEqual(updated.Object, certificate.Object) {
		if err = before(); err != nil {
			return err
		}
		if _, err = certificates.Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
			return err
		}
		return fmt.Errorf("waiting for cert-manager to reissue the public certificate for %s", strings.Join(hosts, ", "))
	}
	if ready, message := certificateReady(certificate); !ready {
		return fmt.Errorf("waiting for cert-manager to issue the public certificate: %s", message)
	}
	secret, err := c.kube.CoreV1().Secrets(ns.Name).Get(ctx, name, metav1.GetOptions{})
	if err != nil || !databasePublicCertificateOwned(secret, d, purpose) || secret.Labels["cnpg.io/reload"] == "" || len(secret.Data[corev1.TLSPrivateKeyKey]) == 0 {
		return fmt.Errorf("the issued public certificate is unavailable")
	}
	if _, err = database.VerifyPublicCertificate(secret.Data[corev1.TLSCertKey], hosts, databasePublicCertificateRoots, time.Now()); err != nil {
		return err
	}
	pooler, err := c.databasePublicCertificatePoolerObject(ctx, d, endpoint, route, string(cluster.GetUID()))
	if err != nil {
		return err
	}
	poolers := c.dynamic.Resource(databasePoolerResource).Namespace(ns.Name)
	current, err := poolers.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if err = before(); err != nil {
			return err
		}
		if _, err = poolers.Create(ctx, pooler, metav1.CreateOptions{}); err != nil {
			return err
		}
		return fmt.Errorf("waiting for the public certificate PgBouncer to start")
	}
	if err != nil {
		return err
	}
	if !databasePublicCertificateOwned(current, d, purpose) || !databasePublicCertificateControlledBy(current.GetOwnerReferences(), "Cluster", string(cluster.GetUID())) {
		return fmt.Errorf("database public certificate PgBouncer ownership changed")
	}
	// Overlay only Hakopod's fields: the API server adds CRD defaults (for
	// example pgbouncer.paused) that a whole-spec comparison would never match.
	proposed := current.DeepCopy()
	currentSpec, _ := proposed.Object["spec"].(map[string]any)
	if currentSpec == nil {
		currentSpec = map[string]any{}
		proposed.Object["spec"] = currentSpec
	}
	overlayDatabaseFields(currentSpec, pooler.Object["spec"].(map[string]any))
	annotations := proposed.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	for key, value := range pooler.GetAnnotations() {
		annotations[key] = value
	}
	proposed.SetAnnotations(annotations)
	if !reflect.DeepEqual(proposed.Object, current.Object) {
		if err = before(); err != nil {
			return err
		}
		if _, err = poolers.Update(ctx, proposed, metav1.UpdateOptions{}); err != nil {
			return err
		}
		return fmt.Errorf("waiting for the public certificate PgBouncer to load its configuration")
	}
	return c.databasePublicCertificatePoolerReady(ctx, d, current, secret)
}

func databasePublicCertificateControlledBy(references []metav1.OwnerReference, kind, uid string) bool {
	for _, ref := range references {
		if ref.Kind == kind && string(ref.UID) == uid && ref.APIVersion == "postgresql.cnpg.io/v1" {
			return true
		}
	}
	return false
}

// The Pooler status records the Secret version PgBouncer loaded. Comparing it
// with the issued Secret also proves that a renewed certificate was reloaded.
func (c *Client) databasePublicCertificatePoolerReady(ctx context.Context, d database.Resource, pooler *unstructured.Unstructured, secret *corev1.Secret) error {
	loadedName, _, _ := unstructured.NestedString(pooler.Object, "status", "secrets", "clientTLS", "name")
	loadedVersion, _, _ := unstructured.NestedString(pooler.Object, "status", "secrets", "clientTLS", "version")
	if loadedName != secret.Name || loadedVersion != secret.ResourceVersion {
		return fmt.Errorf("waiting for the public certificate PgBouncer to load the current certificate")
	}
	deployment, err := c.kube.AppsV1().Deployments(DatabaseNamespace(d.ID)).Get(ctx, pooler.GetName(), metav1.GetOptions{})
	if err != nil || !databasePublicCertificateControlledBy(deployment.OwnerReferences, "Pooler", string(pooler.GetUID())) {
		return fmt.Errorf("waiting for the public certificate PgBouncer deployment")
	}
	replicas := int32(1)
	if deployment.Spec.Replicas != nil {
		replicas = *deployment.Spec.Replicas
	}
	if deployment.Status.ObservedGeneration < deployment.Generation || deployment.Status.UpdatedReplicas != replicas || deployment.Status.ReadyReplicas != replicas || deployment.Status.Replicas != replicas {
		return fmt.Errorf("waiting for the public certificate PgBouncer to become ready")
	}
	return nil
}

func (c *Client) removeDatabasePublicCertificate(ctx context.Context, d database.Resource, purpose string, before func() error) error {
	name, ns := database.PublicCertificatePoolerName(purpose), DatabaseNamespace(d.ID)
	poolers := c.dynamic.Resource(databasePoolerResource).Namespace(ns)
	if current, err := poolers.Get(ctx, name, metav1.GetOptions{}); err == nil {
		if !databasePublicCertificateOwned(current, d, purpose) {
			return fmt.Errorf("database public certificate PgBouncer ownership changed")
		}
		if err = before(); err != nil {
			return err
		}
		if err = poolers.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	certificates := c.dynamic.Resource(certificateResource).Namespace(ns)
	if current, err := certificates.Get(ctx, name, metav1.GetOptions{}); err == nil {
		if !databasePublicCertificateOwned(current, d, purpose) {
			return fmt.Errorf("database public certificate ownership changed")
		}
		if err = before(); err != nil {
			return err
		}
		if err = certificates.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	} else if !apierrors.IsNotFound(err) && !strings.Contains(err.Error(), "could not find the requested resource") {
		return err
	}
	// cert-manager leaves the issued Secret behind; it holds a private key.
	secret, err := c.kube.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !databasePublicCertificateOwned(secret, d, purpose) {
		return fmt.Errorf("database public certificate Secret ownership changed")
	}
	if err = before(); err != nil {
		return err
	}
	if err = c.kube.CoreV1().Secrets(ns).Delete(ctx, name, deleteOptions(secret)); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

// DatabasePublicCertificates lists the issued public certificates of a
// database. It reads only public certificate fields from owned Secrets.
func (c *Client) DatabasePublicCertificates(ctx context.Context, d database.Resource) ([]database.PublicCertificate, error) {
	result := []database.PublicCertificate{}
	if d.Spec.Engine != "postgresql" {
		return result, nil
	}
	secrets, err := c.kube.CoreV1().Secrets(DatabaseNamespace(d.ID)).List(ctx, metav1.ListOptions{LabelSelector: databasePublicCertificateLabel + "," + databaseOwner + "=" + d.ID, Limit: 8})
	if err != nil {
		return nil, fmt.Errorf("database public certificates are unavailable")
	}
	for _, secret := range secrets.Items {
		purpose := secret.Labels[databasePublicCertificateLabel]
		if !databasePublicCertificateOwned(&secret, d, purpose) || !slices.Contains(database.PostgreSQLPublicEndpointPurposes, purpose) {
			continue
		}
		hosts := []string{}
		if block, _ := pem.Decode(secret.Data[corev1.TLSCertKey]); block != nil {
			if leaf, parseErr := x509.ParseCertificate(block.Bytes); parseErr == nil {
				hosts = leaf.DNSNames
			}
		}
		certificate, err := database.VerifyPublicCertificate(secret.Data[corev1.TLSCertKey], hosts, databasePublicCertificateRoots, time.Now())
		if err != nil {
			certificate = database.PublicCertificate{DNSNames: hosts, Trust: "unverified", Message: err.Error()}
		}
		certificate.Purpose = purpose
		result = append(result, certificate)
	}
	slices.SortFunc(result, func(a, b database.PublicCertificate) int { return strings.Compare(a.Purpose, b.Purpose) })
	return result, nil
}

// databasePublicCertificateReservedRoles never sign in through a public
// endpoint. PgBouncer turns a role with no password into one whose password
// is guessable, and the database trusts the Pooler's certificate for
// cnpg_pooler_pgbouncer, so a CloudNativePG role admitted here would be
// reachable without a password.
// ponytail: a refuse list; re-check it when CloudNativePG is upgraded, or switch
// to listing the roles that may sign in if CloudNativePG adds login roles.
var databasePublicCertificateReservedRoles = []string{"postgres", "streaming_replica", "cnpg_pooler_pgbouncer", "cnpg_metrics_exporter"}

// databasePublicCertificateHBA refuses the reserved roles first, then admits
// every other password role to the logical database only, as the direct route
// does. PgBouncer matches the first rule.
func databasePublicCertificateHBA(logicalDatabase string) []any {
	rules := []any{}
	for _, role := range databasePublicCertificateReservedRoles {
		rules = append(rules, "host all "+role+" all reject")
	}
	return append(rules, "hostssl "+logicalDatabase+" all all scram-sha-256", "host all all all reject")
}
