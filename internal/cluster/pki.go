// Package cluster makes nodes equal peers: a shared CA with per-node mTLS
// certificates, one-time join tokens, peer links that replicate the CRDT
// store, and request/stream forwarding to the node that owns a pod.
package cluster

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/mathiassol/cloudify/internal/fsutil"
)

// PKI holds the cluster CA and this node's certificate.
type PKI struct {
	CACert  *x509.Certificate
	CAKey   ed25519.PrivateKey
	CAPEM   []byte
	Pool    *x509.CertPool
	NodeTLS tls.Certificate
	NodeID  string
}

// File names under <data>/keys.
const (
	caCertFile   = "ca.crt"
	caKeyFile    = "ca.key"
	nodeCertFile = "node.crt"
	nodeKeyFile  = "node.key"
)

// NodeDNS is the certificate DNS name for a node.
func NodeDNS(nodeID string) string { return nodeID + ".node.cloudify" }

// Fingerprint returns the hex SHA-256 of a DER certificate.
func Fingerprint(der []byte) string {
	h := sha256.Sum256(der)
	return hex.EncodeToString(h[:])
}

// KeyPin is the pin of a certificate's public key (hex SHA-256 of its
// SubjectPublicKeyInfo), recorded in the node's record (nodes.Node.CertKey).
func KeyPin(c *x509.Certificate) string { return Fingerprint(c.RawSubjectPublicKeyInfo) }

// publicKeyPin is KeyPin for a bare public key.
func publicKeyPin(pub crypto.PublicKey) string {
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return ""
	}
	return Fingerprint(spki)
}

// OwnKeyPin is the pin of this server's certificate.
func (p *PKI) OwnKeyPin() string {
	if len(p.NodeTLS.Certificate) == 0 {
		return ""
	}
	c, err := x509.ParseCertificate(p.NodeTLS.Certificate[0])
	if err != nil {
		return ""
	}
	return KeyPin(c)
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	return n
}

// NewCA creates a fresh cluster CA.
func NewCA(name string) (certPEM, keyPEM []byte, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	tpl := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: "Cloudify cluster CA " + name, Organization: []string{"Cloudify"}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(30, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, pub, priv)
	if err != nil {
		return nil, nil, err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), nil
}

// IssueNodeCert signs a certificate for nodeID's public key.
func IssueNodeCert(caCert *x509.Certificate, caKey crypto.Signer, nodeID string, pub crypto.PublicKey, ips []net.IP) ([]byte, error) {
	tpl := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: nodeID, Organization: []string{"Cloudify node"}},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(10, 0, 0),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:    []string{NodeDNS(nodeID)}, IPAddresses: ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, caCert, pub, caKey)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}

// NewNodeKey generates a node private key, returning PEM and public key.
func NewNodeKey() ([]byte, ed25519.PublicKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), pub, nil
}

// Bootstrap creates CA and node cert for the very first node if missing.
func Bootstrap(keysDir, nodeID, clusterName string) error {
	if _, err := os.Stat(filepath.Join(keysDir, caCertFile)); err == nil {
		if _, err := os.Stat(filepath.Join(keysDir, nodeCertFile)); err == nil {
			return nil
		}
		// A restored cluster: the CA came from a recovery file, this
		// server needs its own certificate.
		return issueOwnCert(keysDir, nodeID)
	}
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		return err
	}
	caPEM, caKeyPEM, err := NewCA(clusterName)
	if err != nil {
		return err
	}
	caCert, caKey, err := parseCA(caPEM, caKeyPEM)
	if err != nil {
		return err
	}
	keyPEM, pub, err := NewNodeKey()
	if err != nil {
		return err
	}
	certPEM, err := IssueNodeCert(caCert, caKey, nodeID, pub, localIPs())
	if err != nil {
		return err
	}
	for name, b := range map[string][]byte{caCertFile: caPEM, caKeyFile: caKeyPEM, nodeCertFile: certPEM, nodeKeyFile: keyPEM} {
		if err := fsutil.WriteFile(filepath.Join(keysDir, name), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// WriteCA stores an existing cluster CA (cluster recovery). Bootstrap then
// issues this server's certificate from it.
func WriteCA(keysDir string, caPEM, caKeyPEM []byte) error {
	if _, _, err := parseCA(caPEM, caKeyPEM); err != nil {
		return fmt.Errorf("cluster CA: %w", err)
	}
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		return err
	}
	for name, b := range map[string][]byte{caCertFile: caPEM, caKeyFile: caKeyPEM} {
		if err := fsutil.WriteFile(filepath.Join(keysDir, name), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func issueOwnCert(keysDir, nodeID string) error {
	caPEM, err := os.ReadFile(filepath.Join(keysDir, caCertFile))
	if err != nil {
		return err
	}
	caKeyPEM, err := os.ReadFile(filepath.Join(keysDir, caKeyFile))
	if err != nil {
		return err
	}
	caCert, caKey, err := parseCA(caPEM, caKeyPEM)
	if err != nil {
		return err
	}
	keyPEM, pub, err := NewNodeKey()
	if err != nil {
		return err
	}
	certPEM, err := IssueNodeCert(caCert, caKey, nodeID, pub, localIPs())
	if err != nil {
		return err
	}
	if err := fsutil.WriteFile(filepath.Join(keysDir, nodeKeyFile), keyPEM, 0o600); err != nil {
		return err
	}
	return fsutil.WriteFile(filepath.Join(keysDir, nodeCertFile), certPEM, 0o600)
}

// WriteJoined stores material received when joining.
func WriteJoined(keysDir string, caPEM, caKeyPEM, certPEM, keyPEM []byte) error {
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		return err
	}
	for name, b := range map[string][]byte{caCertFile: caPEM, caKeyFile: caKeyPEM, nodeCertFile: certPEM, nodeKeyFile: keyPEM} {
		if err := fsutil.WriteFile(filepath.Join(keysDir, name), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func parseCA(certPEM, keyPEM []byte) (*x509.Certificate, ed25519.PrivateKey, error) {
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return nil, nil, errors.New("invalid CA PEM")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	k, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	ek, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, nil, errors.New("CA key is not ed25519")
	}
	return cert, ek, nil
}

// LoadPKI reads CA and node material.
func LoadPKI(keysDir, nodeID string) (*PKI, error) {
	read := func(n string) ([]byte, error) { return os.ReadFile(filepath.Join(keysDir, n)) }
	caPEM, err := read(caCertFile)
	if err != nil {
		return nil, err
	}
	caKeyPEM, err := read(caKeyFile)
	if err != nil {
		return nil, err
	}
	caCert, caKey, err := parseCA(caPEM, caKeyPEM)
	if err != nil {
		return nil, err
	}
	certPEM, err := read(nodeCertFile)
	if err != nil {
		return nil, err
	}
	keyPEM, err := read(nodeKeyFile)
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("node keypair: %w", err)
	}
	// Send the CA with the leaf so joining nodes can verify a pinned fingerprint.
	pair.Certificate = append(pair.Certificate, caCert.Raw)
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return &PKI{CACert: caCert, CAKey: caKey, CAPEM: caPEM, Pool: pool, NodeTLS: pair, NodeID: nodeID}, nil
}

// CAKeyPEM returns the CA private key PEM (join transfer only).
func (p *PKI) CAKeyPEM() []byte {
	kb, _ := x509.MarshalPKCS8PrivateKey(p.CAKey)
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})
}

// CAFingerprint pins the CA in join commands.
func (p *PKI) CAFingerprint() string { return Fingerprint(p.CACert.Raw) }

// verifyChain checks a peer certificate chains to our CA and returns its node
// id. Every server holds the CA key, so this alone does not prove the peer
// is still a member: requirePeer also checks the node record (peerAllowed).
func (p *PKI) verifyChain(certs []*x509.Certificate) (string, error) {
	if len(certs) == 0 {
		return "", errors.New("no peer certificate")
	}
	_, err := certs[0].Verify(x509.VerifyOptions{Roots: p.Pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
	if err != nil {
		return "", err
	}
	return certs[0].Subject.CommonName, nil
}

// ServerTLS is the peer listener config (client certs optional so /peer/join works).
func (p *PKI) ServerTLS() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{p.NodeTLS},
		ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: p.Pool, NextProtos: []string{"http/1.1"}}
}

// ClientTLS dials peers, accepting any node certificate from our CA.
func (p *PKI) ClientTLS() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{p.NodeTLS}, InsecureSkipVerify: true,
		NextProtos: []string{"http/1.1"},
		// Peers are dialled by address, so Go's hostname check cannot apply;
		// VerifyConnection checks the chain against the cluster CA instead, and
		// unlike VerifyPeerCertificate it also runs on resumed sessions.
		VerifyConnection: func(cs tls.ConnectionState) error {
			_, err := p.verifyChain(cs.PeerCertificates)
			return err
		}}
}

// PinnedTLS verifies a server chains to a CA with the given fingerprint
// (used by a joining node that has no CA yet).
func PinnedTLS(caFingerprint string) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, NextProtos: []string{"http/1.1"},
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 {
				return errors.New("no certificate")
			}
			leaf, err := x509.ParseCertificate(raw[0])
			if err != nil {
				return err
			}
			for _, r := range raw[1:] {
				if Fingerprint(r) != caFingerprint {
					continue
				}
				ca, err := x509.ParseCertificate(r)
				if err != nil {
					return err
				}
				pool := x509.NewCertPool()
				pool.AddCert(ca)
				_, err = leaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
				return err
			}
			return errors.New("peer is not part of the expected cluster (CA fingerprint mismatch)")
		}}
}

func localIPs() []net.IP {
	var out []net.IP
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && !ipn.IP.IsLoopback() {
				out = append(out, ipn.IP)
			}
		}
	}
	return out
}
