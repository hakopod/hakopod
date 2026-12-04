package database

import (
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
)

// testPublicChain returns a leaf+intermediate chain for hosts and a pool that
// trusts its root. It stands in for an ACME issuer in unit tests only.
func testPublicChain(t *testing.T, hosts []string, notAfter time.Time) ([]byte, *x509.CertPool) {
	t.Helper()
	issue := func(template, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if parent == nil {
			parent, parentKey = template, key
		}
		raw, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, parentKey)
		if err != nil {
			t.Fatal(err)
		}
		certificate, err := x509.ParseCertificate(raw)
		if err != nil {
			t.Fatal(err)
		}
		return certificate, key
	}
	now := time.Now()
	root, rootKey := issue(&x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test Root"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(48 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, nil, nil)
	intermediate, intermediateKey := issue(&x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "Test Intermediate"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(48 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}, root, rootKey)
	leaf, _ := issue(&x509.Certificate{SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: hosts[0]}, DNSNames: hosts, NotBefore: now.Add(-time.Hour), NotAfter: notAfter, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}, intermediate, intermediateKey)
	pool := x509.NewCertPool()
	pool.AddCert(root)
	chain := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: intermediate.Raw})...)
	return chain, pool
}

func TestVerifyPublicCertificateRequiresTrustedChainForEveryHost(t *testing.T) {
	host := "database-25432.db.example.test"
	chain, roots := testPublicChain(t, []string{host}, time.Now().Add(24*time.Hour))
	certificate, err := VerifyPublicCertificate(chain, []string{host}, roots, time.Now())
	if err != nil || certificate.Trust != "system" || certificate.Issuer != "CN=Test Intermediate" || len(certificate.Fingerprint) != 64 || certificate.DNSNames[0] != host {
		t.Fatal("trusted chain was rejected", certificate, err)
	}
	// The system trust store does not contain the test root, exactly as it
	// would not contain a private CA or an ACME staging root.
	if _, err = VerifyPublicCertificate(chain, []string{host}, nil, time.Now()); err == nil || !strings.Contains(err.Error(), "not publicly trusted") {
		t.Fatal("private chain passed as publicly trusted", err)
	}
	if _, err = VerifyPublicCertificate(chain, []string{host, "other.example.test"}, roots, time.Now()); err == nil {
		t.Fatal("certificate verified for a hostname it does not name")
	}
	if _, err = VerifyPublicCertificate(chain, []string{host}, roots, time.Now().Add(72*time.Hour)); err == nil {
		t.Fatal("expired certificate verified")
	}
	if _, err = VerifyPublicCertificate([]byte("not a certificate"), []string{host}, roots, time.Now()); err == nil {
		t.Fatal("invalid chain verified")
	}
}

func TestPublicEndpointCertificateNormalizesAndKeepsStoredShape(t *testing.T) {
	base := PublicEndpointSpec{Purpose: "read_write", SourceCIDRs: []string{"192.0.2.0/24"}, MaxConnections: 8}
	for input, want := range map[string]string{"": "", "database": "", "public": "public"} {
		spec := base
		spec.Certificate = input
		normalized, err := spec.Normalize()
		if err != nil || normalized.Certificate != want {
			t.Fatal("certificate normalized incorrectly", input, normalized.Certificate, err)
		}
	}
	spec := base
	spec.Certificate = "letsencrypt"
	if _, err := spec.Normalize(); err == nil {
		t.Fatal("unknown certificate choice accepted")
	}
	database := base
	database.Certificate = "database"
	if !base.Equal(database) {
		t.Fatal("explicit database certificate changed an existing endpoint spec")
	}
}

func TestPublicCertificateRouteUsesDedicatedPgBouncerAndKeepsDatabaseFingerprints(t *testing.T) {
	s := Spec{Engine: "postgresql", Replicas: 1, Pooling: &Pooling{Mode: "transaction", ReadOnly: true}}
	for _, purpose := range PostgreSQLPublicEndpointPurposes {
		direct, err := PublicEndpointRouteFor(s, purpose)
		if err != nil {
			t.Fatal(err)
		}
		same, err := PublicEndpointRouteForEndpoint(s, PublicEndpointSpec{Purpose: purpose})
		if err != nil || same.Fingerprint() != direct.Fingerprint() || !same.Equal(direct) {
			t.Fatal("database certificate route changed its reviewed fingerprint", purpose)
		}
		public, err := PublicEndpointRouteForEndpoint(s, PublicEndpointSpec{Purpose: purpose, Certificate: PublicEndpointCertificatePublic})
		if err != nil || public.Certificate != "public" || public.Routing != "pgbouncer_public_certificate" || public.BackendService != PublicCertificatePoolerName(purpose) || public.BackendPortName != "pgbouncer" || public.BackendPort != 5432 || public.ReadOnly != direct.ReadOnly || public.Pooled != direct.Pooled {
			t.Fatal("public certificate route is wrong", purpose, public, err)
		}
		if public.Fingerprint() == direct.Fingerprint() || public.Equal(direct) {
			t.Fatal("public certificate route reused the database route identity", purpose)
		}
	}
	if _, err := PublicEndpointRouteForEndpoint(Spec{Engine: "mysql"}, PublicEndpointSpec{Purpose: "read_write", Certificate: PublicEndpointCertificatePublic}); err == nil {
		t.Fatal("public certificate accepted for a non-PostgreSQL route")
	}
}

func TestPublicCertificateCapabilitiesArePostgreSQLOnly(t *testing.T) {
	postgres := PublicEndpointCapabilitiesFor(Spec{Engine: "postgresql", Version: "17", Replicas: 1, TLS: &TLSConfig{Mode: "required"}})
	if postgres.Available && (!postgres.PublicCertificate.Available || len(postgres.PublicCertificate.Purposes) != 2) {
		t.Fatal("PostgreSQL public certificate capability is missing", postgres)
	}
	mysql := PublicEndpointCapabilitiesFor(Spec{Engine: "mysql"})
	if mysql.PublicCertificate.Available || mysql.PublicCertificate.UnavailableReason == "" || len(mysql.PublicCertificate.Purposes) != 0 {
		t.Fatal("non-PostgreSQL engine offered a public certificate", mysql.PublicCertificate)
	}
}
