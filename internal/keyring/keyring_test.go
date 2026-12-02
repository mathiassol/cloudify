package keyring

import "testing"

func TestSealOpen(t *testing.T) {
	k, _ := New(Generate())
	s, err := k.Seal([]byte("hunter2"), []byte("secret:db"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := k.Open(s, []byte("secret:db"))
	if err != nil || string(p) != "hunter2" {
		t.Fatalf("%q %v", p, err)
	}
	if _, err := k.Open(s, []byte("secret:other")); err == nil {
		t.Fatal("AD not bound")
	}
	k2, _ := New(Generate())
	if _, err := k2.Open(s, []byte("secret:db")); err == nil {
		t.Fatal("wrong key opened")
	}
	if !k.Verify([]byte("x"), k.MAC([]byte("x"))) || k.Verify([]byte("y"), k.MAC([]byte("x"))) {
		t.Fatal("mac")
	}
}
