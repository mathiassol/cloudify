package mesh

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net/netip"
)

// Disco packets probe candidate paths between nodes. They share the mesh
// UDP socket with WireGuard and are authenticated with a key derived from
// the cluster master key, so outsiders cannot redirect traffic.
//
//	"CFYD" | type(1) | txid(12) | len(1) sender | [pong: len(1) observed addr] | mac(16)

var discoMagic = []byte("CFYD")

const (
	discoPing = 1
	discoPong = 2
)

type disco struct {
	Type     byte
	TxID     [12]byte
	Sender   string
	Observed netip.AddrPort // pong: where the ping came from (our public view)
}

func isDisco(b []byte) bool { return len(b) > 4+1+12+1+16 && bytes.Equal(b[:4], discoMagic) }

func newTxID() (t [12]byte) { _, _ = rand.Read(t[:]); return }

func (d disco) marshal(key []byte) []byte {
	var b bytes.Buffer
	b.Write(discoMagic)
	b.WriteByte(d.Type)
	b.Write(d.TxID[:])
	b.WriteByte(byte(len(d.Sender)))
	b.WriteString(d.Sender)
	if d.Type == discoPong {
		obs := d.Observed.String()
		b.WriteByte(byte(len(obs)))
		b.WriteString(obs)
	}
	m := hmac.New(sha256.New, key)
	m.Write(b.Bytes())
	b.Write(m.Sum(nil)[:16])
	return b.Bytes()
}

// parseDiscoAny accepts a packet authenticated with any of keys (the current
// key generation and, during a key rotation, the other accepted one).
func parseDiscoAny(p []byte, keys [][]byte) (disco, error) {
	err := errors.New("no disco key")
	for _, k := range keys {
		var d disco
		if d, err = parseDisco(p, k); err == nil {
			return d, nil
		}
	}
	return disco{}, err
}

func parseDisco(p, key []byte) (disco, error) {
	var d disco
	if !isDisco(p) {
		return d, errors.New("not disco")
	}
	body, mac := p[:len(p)-16], p[len(p)-16:]
	m := hmac.New(sha256.New, key)
	m.Write(body)
	if !hmac.Equal(m.Sum(nil)[:16], mac) {
		return d, errors.New("bad disco mac")
	}
	r := body[4:]
	d.Type = r[0]
	copy(d.TxID[:], r[1:13])
	r = r[13:]
	n := int(r[0])
	if len(r) < 1+n {
		return d, errors.New("short disco")
	}
	d.Sender = string(r[1 : 1+n])
	r = r[1+n:]
	if d.Type == discoPong {
		if len(r) < 1 || len(r) < 1+int(r[0]) {
			return d, errors.New("short pong")
		}
		d.Observed, _ = netip.ParseAddrPort(string(r[1 : 1+int(r[0])]))
	}
	return d, nil
}
