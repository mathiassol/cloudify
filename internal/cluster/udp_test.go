package cluster

import (
	"bufio"
	"bytes"
	"net"
	"sync"
	"testing"
)

func TestPacketConn(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	pa := &packetConn{Conn: a, r: bufio.NewReader(a)}
	pb := &packetConn{Conn: b, r: bufio.NewReader(b)}
	msgs := [][]byte{[]byte("hello"), {}, bytes.Repeat([]byte("x"), 1400), bytes.Repeat([]byte("y"), 65535)}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for _, m := range msgs {
			if _, err := pa.Write(m); err != nil {
				t.Error(err)
			}
		}
	}()
	buf := make([]byte, 65535)
	for i, want := range msgs {
		n, err := pb.Read(buf)
		if err != nil || !bytes.Equal(buf[:n], want) {
			t.Fatalf("datagram %d: %d bytes, %v", i, n, err)
		}
	}
	wg.Wait()
	// A datagram larger than the reader's buffer is cut, and the next one
	// still arrives whole.
	go func() { _, _ = pa.Write(bytes.Repeat([]byte("z"), 100)); _, _ = pa.Write([]byte("next")) }()
	small := make([]byte, 10)
	if n, err := pb.Read(small); err != nil || n != 10 {
		t.Fatalf("cut datagram: %d %v", n, err)
	}
	if n, err := pb.Read(buf); err != nil || string(buf[:n]) != "next" {
		t.Fatalf("after a cut datagram: %q %v", buf[:n], err)
	}
	if _, err := pa.Write(make([]byte, 70000)); err == nil {
		t.Fatal("oversized datagram accepted")
	}
}
