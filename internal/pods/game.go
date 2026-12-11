package pods

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// Game query protocols.
const (
	QueryMinecraft = "minecraft" // Java edition server list ping (TCP)
	QuerySource    = "source"    // Valve A2S_INFO (UDP): CS2, Rust, ARK, Valheim, Garry's Mod, ...
)

// GameQuery says how to ask a game server for its players.
type GameQuery struct {
	Protocol string `json:"protocol"`
	Port     int    `json:"port"` // inside the pod
}

// Players is a game server's answer.
type Players struct {
	Online    int       `json:"online"`
	Max       int       `json:"max"`
	Names     []string  `json:"names,omitempty"` // a sample (Minecraft sends up to 12)
	Version   string    `json:"version,omitempty"`
	Name      string    `json:"name,omitempty"` // server name or message of the day
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

func (q *GameQuery) validate() error {
	if q == nil {
		return nil
	}
	switch q.Protocol {
	case QueryMinecraft, QuerySource:
	default:
		return fmt.Errorf("query protocol must be minecraft or source")
	}
	if q.Port <= 0 || q.Port > 65535 {
		return fmt.Errorf("query port must be 1 to 65535")
	}
	return nil
}

// QueryGame asks the game server at addr (host:port).
func QueryGame(ctx context.Context, protocol, addr string) (Players, error) {
	switch protocol {
	case QueryMinecraft:
		return queryMinecraft(ctx, addr)
	case QuerySource:
		return querySource(ctx, addr)
	}
	return Players{}, fmt.Errorf("unknown protocol %q", protocol)
}

// ---- Minecraft server list ping ----

func writeVarInt(b *bytes.Buffer, v int) {
	u := uint32(v)
	for {
		if u&^0x7f == 0 {
			b.WriteByte(byte(u))
			return
		}
		b.WriteByte(byte(u&0x7f | 0x80))
		u >>= 7
	}
}

func readVarInt(r io.ByteReader) (int, error) {
	var v uint32
	for i := 0; i < 5; i++ {
		c, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= uint32(c&0x7f) << (7 * i)
		if c&0x80 == 0 {
			return int(int32(v)), nil
		}
	}
	return 0, errors.New("varint too long")
}

type byteReader struct{ r io.Reader }

func (b byteReader) ReadByte() (byte, error) {
	var x [1]byte
	_, err := io.ReadFull(b.r, x[:])
	return x[0], err
}

func queryMinecraft(ctx context.Context, addr string) (Players, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return Players{}, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	host, portS, _ := net.SplitHostPort(addr)
	port, _ := strconv.ParseUint(portS, 10, 16)
	var hs bytes.Buffer
	writeVarInt(&hs, 0x00) // handshake
	writeVarInt(&hs, 767)  // protocol version (any works for a status request)
	writeVarInt(&hs, len(host))
	hs.WriteString(host)
	_ = binary.Write(&hs, binary.BigEndian, uint16(port))
	writeVarInt(&hs, 1) // next state: status
	var pkt bytes.Buffer
	writeVarInt(&pkt, hs.Len())
	pkt.Write(hs.Bytes())
	pkt.Write([]byte{0x01, 0x00}) // status request
	if _, err := c.Write(pkt.Bytes()); err != nil {
		return Players{}, err
	}
	br := byteReader{c}
	if _, err := readVarInt(br); err != nil { // packet length
		return Players{}, err
	}
	if id, err := readVarInt(br); err != nil || id != 0 {
		return Players{}, fmt.Errorf("unexpected answer")
	}
	n, err := readVarInt(br)
	if err != nil || n <= 0 || n > 1<<20 {
		return Players{}, fmt.Errorf("bad status length")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(c, buf); err != nil {
		return Players{}, err
	}
	return parseMinecraftStatus(buf)
}

func parseMinecraftStatus(buf []byte) (Players, error) {
	var st struct {
		Version struct {
			Name string `json:"name"`
		} `json:"version"`
		Players struct {
			Max    int `json:"max"`
			Online int `json:"online"`
			Sample []struct {
				Name string `json:"name"`
			} `json:"sample"`
		} `json:"players"`
		Description json.RawMessage `json:"description"`
	}
	if err := json.Unmarshal(buf, &st); err != nil {
		return Players{}, err
	}
	p := Players{Online: st.Players.Online, Max: st.Players.Max, Version: st.Version.Name, Name: motd(st.Description)}
	for _, s := range st.Players.Sample {
		p.Names = append(p.Names, s.Name)
	}
	return p, nil
}

// motd flattens a Minecraft chat component to plain text.
func motd(raw json.RawMessage) string { return stripCodes(chatText(raw)) }

func chatText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var c struct {
		Text  string            `json:"text"`
		Extra []json.RawMessage `json:"extra"`
	}
	if json.Unmarshal(raw, &c) != nil {
		return ""
	}
	out := c.Text
	for _, e := range c.Extra {
		out += chatText(e)
	}
	return out
}

// stripCodes removes Minecraft formatting codes (a section sign and a letter).
func stripCodes(s string) string {
	var b strings.Builder
	skip := false
	for _, r := range s {
		if skip {
			skip = false
			continue
		}
		if r == '§' {
			skip = true
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// ---- Source A2S_INFO ----

func querySource(ctx context.Context, addr string) (Players, error) {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return Players{}, err
	}
	defer c.Close()
	base := append([]byte{0xFF, 0xFF, 0xFF, 0xFF, 0x54}, []byte("Source Engine Query\x00")...)
	req := base
	buf := make([]byte, 1400)
	for attempt := 0; attempt < 3; attempt++ {
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := c.Write(req); err != nil {
			return Players{}, err
		}
		n, err := c.Read(buf)
		if err != nil {
			if attempt == 2 {
				return Players{}, err
			}
			continue
		}
		b := buf[:n]
		if len(b) >= 9 && b[4] == 0x41 { // a challenge: ask again with it
			req = append(append([]byte(nil), base...), b[5:9]...)
			continue
		}
		return parseA2S(b)
	}
	return Players{}, errors.New("no answer")
}

func parseA2S(b []byte) (Players, error) {
	if len(b) < 6 || b[4] != 0x49 {
		return Players{}, errors.New("not an A2S_INFO answer")
	}
	r := bytes.NewReader(b[6:]) // header, type, protocol
	str := func() string {
		var s []byte
		for {
			c, err := r.ReadByte()
			if err != nil || c == 0 {
				return string(s)
			}
			s = append(s, c)
		}
	}
	name := str()
	str() // map
	str() // folder
	game := str()
	var id uint16
	_ = binary.Read(r, binary.LittleEndian, &id)
	players, _ := r.ReadByte()
	maxP, _ := r.ReadByte()
	return Players{Online: int(players), Max: int(maxP), Name: name, Version: game}, nil
}
