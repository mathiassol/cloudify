package pods

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"testing"
)

// fakeMinecraft answers one server list ping.
func fakeMinecraft(t *testing.T, status string) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		br := byteReader{c}
		for i := 0; i < 2; i++ { // handshake, then status request
			n, err := readVarInt(br)
			if err != nil {
				return
			}
			buf := make([]byte, n)
			if _, err := c.Read(buf); err != nil {
				return
			}
		}
		var body bytes.Buffer
		writeVarInt(&body, 0)
		writeVarInt(&body, len(status))
		body.WriteString(status)
		var pkt bytes.Buffer
		writeVarInt(&pkt, body.Len())
		pkt.Write(body.Bytes())
		_, _ = c.Write(pkt.Bytes())
	}()
	return ln.Addr().String()
}

func TestQueryMinecraft(t *testing.T) {
	addr := fakeMinecraft(t, `{"version":{"name":"Paper 1.21.4","protocol":769},"players":{"max":20,"online":2,"sample":[{"name":"Ann","id":"x"},{"name":"Bob","id":"y"}]},"description":{"text":"§aMy","extra":[{"text":" server"}]}}`)
	p, err := QueryGame(context.Background(), QueryMinecraft, addr)
	if err != nil {
		t.Fatal(err)
	}
	if p.Online != 2 || p.Max != 20 || p.Version != "Paper 1.21.4" || p.Name != "My server" || len(p.Names) != 2 || p.Names[1] != "Bob" {
		t.Fatalf("%+v", p)
	}
}

func TestQuerySource(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 1400)
		for i := 0; i < 2; i++ {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if n == 25 { // no challenge yet: send one
				_, _ = pc.WriteTo([]byte{0xFF, 0xFF, 0xFF, 0xFF, 0x41, 1, 2, 3, 4}, from)
				continue
			}
			if !bytes.Equal(buf[25:29], []byte{1, 2, 3, 4}) {
				return
			}
			var b bytes.Buffer
			b.Write([]byte{0xFF, 0xFF, 0xFF, 0xFF, 0x49, 17})
			b.WriteString("Valheim Server\x00dungeon\x00valheim\x00Valheim\x00")
			_ = binary.Write(&b, binary.LittleEndian, uint16(0))
			b.Write([]byte{3, 10})
			_, _ = pc.WriteTo(b.Bytes(), from)
		}
	}()
	p, err := QueryGame(context.Background(), QuerySource, pc.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	if p.Online != 3 || p.Max != 10 || p.Name != "Valheim Server" || p.Version != "Valheim" {
		t.Fatalf("%+v", p)
	}
}

func TestGameSpecValidation(t *testing.T) {
	s := Spec{Name: "mc", Image: "x", Console: true, Isolation: "vm"}
	if s.Normalize() == nil {
		t.Fatal("console on a VM accepted")
	}
	s = Spec{Name: "mc", Image: "x", Query: &GameQuery{Protocol: "quake", Port: 1}}
	if s.Normalize() == nil {
		t.Fatal("unknown query protocol accepted")
	}
	s = Spec{Name: "mc", Image: "x", Console: true, Query: &GameQuery{Protocol: QueryMinecraft, Port: 25565}}
	if err := s.Normalize(); err != nil {
		t.Fatal(err)
	}
}
