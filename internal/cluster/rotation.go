package cluster

// Master key rotation.
//
// A removed server is refused by the others, but it still holds the master
// key: with it, it could sign session tokens and mesh packets, and open any
// sealed value it gets hold of later. Rotating replaces the key everywhere
// else. Each rotation has its own generation number and its own replicated
// document (key_rotations/<generation>) with one field per phase:
//
//  1. distributing: the coordinator generates the key and, for every server
//     that is not removed, stores it sealed to that server's box key
//     (key_deliveries, nacl box SealAnonymous). Each server opens its copy,
//     keeps it as "pending" (Verify accepts it; nothing is sealed or signed
//     with it) and reports in its node record that it holds it. Offline
//     servers catch up when they reconnect; the rotation waits for them.
//  2. switched: once every server holds the key, every server makes it
//     current. Verify accepts the old and new generation meanwhile.
//  3. done: once every server uses it, the old generation stops verifying
//     anything (everyone signs in again once). It stays for opening old data.
//  4. resealed: stored values are re-sealed with the new generation
//     (core.Resealer): replicated ones by the coordinator, local ones by
//     each server.
//
// Why this is safe without consensus: a server never holds two keys for one
// generation number (keyring.Hold refuses), and the switch needs every server
// to report holding the generation's key. So at most one key per number can
// ever be switched to, even if two servers coordinate at once with stale
// views. Restarts (a new request, a server removed after it got the key,
// servers holding different keys after a race) always take a new number.
// Phases are separate fields, so a later phase is never overwritten by an
// earlier one (last-writer-wins applies per field), and the highest
// generation with a document is the rotation everyone follows.
//
// The coordinator is the online server with the lowest id among those that
// support rotation. Every step is idempotent, so any server that becomes
// coordinator carries on where the last one stopped.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/nacl/box"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/store"
)

const (
	colRotations = "key_rotations"
	colRequests  = "key_rotation_requests"
	colDelivery  = "key_deliveries"

	phaseDistributing = "distributing"
	phaseSwitched     = "switched"
	phaseDone         = "done"
	phaseResealed     = "resealed"
)

var phaseOrder = []string{phaseDistributing, phaseSwitched, phaseDone, phaseResealed}

func rankOf(phase string) int {
	for i, p := range phaseOrder {
		if p == phase {
			return i + 1
		}
	}
	return 0
}

// RotationSettle is how long the coordinator waits, after it first sees a
// rotation in its current form with every server holding the key, before it
// switches: a rotation started at the same moment elsewhere replicates first.
var RotationSettle = 3 * time.Second

// RotationTick is how often servers look at the rotation without a change.
var RotationTick = 5 * time.Second

// phaseRec is one phase of one generation's rotation (a field of its document).
type phaseRec struct {
	KeyID string    `json:"keyId"`
	At    time.Time `json:"at"`
	By    string    `json:"by"`
	// distributing: the MAC floor while switching (the generation the cluster
	// used before), why, and which requests it serves.
	Floor    int      `json:"floor,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	Requests []string `json:"requests,omitempty"`
	// resealed
	Reseal *core.ResealStats `json:"reseal,omitempty"`
}

// rotationState is the rotation everyone follows: the highest generation with
// a document, at the highest phase recorded for it.
type rotationState struct {
	Gen      int
	KeyID    string // from the highest phase: that is the key it applies to
	Phase    string
	Floor    int
	Reason   string
	Requests []string
	Started  time.Time
	Finished time.Time
	Reseal   core.ResealStats
}

func (s rotationState) rank() int      { return rankOf(s.Phase) }
func (s rotationState) finished() bool { return s.Phase == phaseResealed }

// rotationRequest asks for a rotation (a server was removed, or an owner
// asked). Each is its own document, so close requests never overwrite each
// other; a rotation lists the requests it serves.
type rotationRequest struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	By     string    `json:"by"` // node that recorded it
	Reason string    `json:"reason"`
}

// keyDelivery is one key generation sealed to one server's box key.
type keyDelivery struct {
	Gen    int       `json:"gen"`
	KeyID  string    `json:"keyId"`
	Node   string    `json:"node"`
	BoxKey string    `json:"boxKey"` // the public key it is sealed to
	Sealed string    `json:"sealed"`
	By     string    `json:"by"`
	At     time.Time `json:"at"`
}

type deliveryPayload struct {
	Gen   int    `json:"gen"`
	KeyID string `json:"keyId"`
	Key   []byte `json:"key"`
}

func genDocID(g int) string { return fmt.Sprintf("%08d", g) }

func deliveryID(gen int, kid, node string) string { return fmt.Sprintf("%d.%s.%s", gen, kid, node) }

type rotator struct {
	mu   sync.Mutex // one tick at a time
	kick chan struct{}
	// settle tracking (coordinator)
	seenKey string
	seenAt  time.Time

	infoMu   sync.Mutex
	note     string // why the coordinator waits
	conflict string // this server's keys disagree with the cluster's
}

func (m *Module) setNote(s string) {
	m.rot.infoMu.Lock()
	m.rot.note = s
	m.rot.infoMu.Unlock()
}

func (m *Module) setConflict(s string) {
	m.rot.infoMu.Lock()
	changed := m.rot.conflict != s
	m.rot.conflict = s
	m.rot.infoMu.Unlock()
	if changed && s != "" {
		m.log.Warn("master key rotation", "problem", s)
	}
}

// keyInfo is what this server publishes in its node record: its highest held
// generation (and that key's id) and its current one.
func (m *Module) keyInfo() nodes.KeyInfo {
	cur, _ := m.c.Keys.Current()
	h, hid := m.c.Keys.Highest()
	ki := nodes.KeyInfo{Gen: h, ID: hid, Current: cur}
	if m.box != nil {
		ki.BoxKey = base64.StdEncoding.EncodeToString(m.box.Public[:])
	}
	return ki
}

func (m *Module) kickRotation() {
	select {
	case m.rot.kick <- struct{}{}:
	default:
	}
}

func (m *Module) rotationLoop(ctx context.Context) {
	defer m.wg.Done()
	ch, unsub := m.c.Store.Subscribe()
	defer unsub()
	t := time.NewTicker(RotationTick)
	defer t.Stop()
	for {
		m.rotationTick(ctx)
		select {
		case <-ctx.Done():
			return
		case c, ok := <-ch:
			if !ok {
				return
			}
			if c.Col != colRotations && c.Col != colRequests && c.Col != colDelivery && c.Col != "nodes" {
				continue
			}
		drain:
			for {
				select {
				case <-ch:
				default:
					break drain
				}
			}
		case <-m.rot.kick:
		case <-t.C:
		}
	}
}

// loadRotation returns the rotation to follow and, per generation, the key id
// its highest recorded phase applies to.
func (m *Module) loadRotation() (rotationState, bool, map[int]string) {
	auth := map[int]string{}
	docs, _ := m.c.Store.ListRaw(colRotations)
	var st rotationState
	for _, d := range docs {
		g, err := strconv.Atoi(d.ID)
		if err != nil || g < 2 {
			continue
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(d.JSON, &fields) != nil {
			continue
		}
		var s rotationState
		for _, p := range phaseOrder {
			var r phaseRec
			raw, ok := fields[p]
			if !ok || json.Unmarshal(raw, &r) != nil || r.KeyID == "" {
				continue
			}
			s.Gen, s.KeyID, s.Phase = g, r.KeyID, p
			switch p {
			case phaseDistributing:
				s.Floor, s.Reason, s.Requests, s.Started = r.Floor, r.Reason, r.Requests, r.At
			case phaseResealed:
				s.Finished = r.At
				if r.Reseal != nil {
					s.Reseal = *r.Reseal
				}
			}
		}
		if s.Gen == 0 {
			continue
		}
		auth[g] = s.KeyID
		if s.Gen > st.Gen {
			st = s
		}
	}
	return st, st.Gen > 0, auth
}

func (m *Module) savePhase(gen int, phase string, r phaseRec) error {
	return m.c.Store.Put(colRotations, genDocID(gen), map[string]any{phase: r})
}

// pendingRequests lists requests the followed rotation does not serve.
func (m *Module) pendingRequests(st rotationState) []rotationRequest {
	served := map[string]bool{}
	for _, id := range st.Requests {
		served[id] = true
	}
	l, _ := store.NewCollection[rotationRequest](m.c.Store, colRequests).List()
	var out []rotationRequest
	for _, r := range l {
		if r.ID != "" && !served[r.ID] {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// RequestRotation asks for a master key rotation. The coordinator starts it
// as soon as every server supports rotation and no update is running.
func (m *Module) RequestRotation(reason string) error {
	req := rotationRequest{ID: ids.New(), At: time.Now().UTC(), By: m.c.NodeID, Reason: reason}
	if err := store.NewCollection[rotationRequest](m.c.Store, colRequests).Put(req.ID, req); err != nil {
		return err
	}
	m.log.Info("master key rotation requested", "reason", reason)
	m.kickRotation()
	return nil
}

// Rotated reports whether the cluster's master key was ever rotated (servers
// on versions without rotation cannot open what is sealed since), and
// describes an unfinished rotation (busy) or "".
func (m *Module) Rotated() (rotated bool, busy string) {
	st, has, _ := m.loadRotation()
	h, _ := m.c.Keys.Highest()
	rotated = has || h > 1
	if has && !st.finished() {
		busy = fmt.Sprintf("a master key rotation to generation %d is %s", st.Gen, st.Phase)
	}
	if p, _ := m.c.Keys.Pending(); p > 0 && busy == "" {
		busy = fmt.Sprintf("this server holds a pending master key generation %d", p)
	}
	return rotated, busy
}

func (m *Module) rotationTick(ctx context.Context) {
	m.rot.mu.Lock()
	defer m.rot.mu.Unlock()
	st, has, auth := m.loadRotation()
	if has {
		m.followRotation(st, auth)
	}
	m.syncKeyRecord()
	if has {
		m.resealLocal(ctx, st)
	}
	if m.isKeyCoordinator() {
		m.coordinateRotation(ctx, st, has, auth)
	} else {
		m.setNote("")
	}
}

// followRotation brings this server's keyring in line with the rotation.
func (m *Module) followRotation(st rotationState, auth map[int]string) {
	keys := m.c.Keys
	m.setConflict("")
	m.openDeliveries(auth)
	cur, curID := keys.Current()
	switch {
	case st.Gen > cur:
		_ = keys.SetFloor(st.Floor)
		_, id, held := keys.Key(st.Gen)
		switch {
		case held && id == st.KeyID:
			if err := keys.SetPending(st.Gen); err != nil {
				m.setConflict(err.Error())
				return
			}
			if st.rank() >= rankOf(phaseSwitched) {
				if err := keys.Promote(st.Gen); err != nil {
					m.setConflict(err.Error())
					return
				}
				m.log.Info("now sealing and signing with the new master key", "generation", st.Gen)
			}
		case held && st.rank() >= rankOf(phaseSwitched):
			m.setConflict(fmt.Sprintf("this server holds a different key for generation %d than the one the cluster switched to; rotate again (the cluster then moves past it)", st.Gen))
		case !held && st.rank() >= rankOf(phaseSwitched):
			m.setConflict(fmt.Sprintf("this server lacks the key of generation %d that the cluster switched to; the coordinator delivers it", st.Gen))
		}
	case st.Gen == cur:
		if curID != st.KeyID {
			m.setConflict(fmt.Sprintf("this server uses a different key for generation %d than the cluster's rotation", cur))
			return
		}
		if st.rank() >= rankOf(phaseDone) {
			_ = keys.SetFloor(cur)
		}
	default:
		m.setConflict(fmt.Sprintf("this server uses key generation %d, newer than the cluster's rotation records (%d)", cur, st.Gen))
	}
}

// openDeliveries holds every generation delivered to this server that it
// lacks, as long as it is the key that generation's rotation records name.
func (m *Module) openDeliveries(auth map[int]string) {
	l, _ := store.NewCollection[keyDelivery](m.c.Store, colDelivery).FindBy("node", m.c.NodeID)
	held := m.c.Keys.Held()
	for _, d := range l {
		if _, ok := held[d.Gen]; ok || auth[d.Gen] != d.KeyID {
			continue
		}
		key, err := m.openDelivery(d)
		if err != nil {
			continue // sealed to an older box key: the coordinator re-delivers
		}
		if err := m.c.Keys.Hold(d.Gen, key); err != nil {
			m.setConflict(err.Error())
			continue
		}
		held[d.Gen] = d.KeyID
		m.log.Info("received a master key generation", "generation", d.Gen)
	}
}

func (m *Module) openDelivery(d keyDelivery) ([]byte, error) {
	sealed, err := base64.StdEncoding.DecodeString(d.Sealed)
	if err != nil {
		return nil, err
	}
	plain, ok := box.OpenAnonymous(nil, sealed, &m.box.Public, &m.box.Private)
	if !ok {
		return nil, errors.New("not sealed to this server's box key")
	}
	var p deliveryPayload
	if err := json.Unmarshal(plain, &p); err != nil || p.Gen != d.Gen || p.KeyID != d.KeyID || keyring.KeyID(p.Key) != d.KeyID {
		return nil, errors.New("the delivered key does not match its record")
	}
	return p.Key, nil
}

func (m *Module) deliver(n nodes.Node, gen int, kid string, key []byte) error {
	pub, err := base64.StdEncoding.DecodeString(n.BoxKey)
	if err != nil || len(pub) != 32 {
		return fmt.Errorf("server %s has an invalid box key", n.Name)
	}
	var pk [32]byte
	copy(pk[:], pub)
	payload, _ := json.Marshal(deliveryPayload{Gen: gen, KeyID: kid, Key: key})
	sealed, err := box.SealAnonymous(nil, payload, &pk, rand.Reader)
	if err != nil {
		return err
	}
	d := keyDelivery{Gen: gen, KeyID: kid, Node: n.ID, BoxKey: n.BoxKey, Sealed: base64.StdEncoding.EncodeToString(sealed),
		By: m.c.NodeID, At: time.Now().UTC()}
	return store.NewCollection[keyDelivery](m.c.Store, colDelivery).Put(deliveryID(gen, kid, n.ID), d)
}

// syncKeyRecord publishes this server's box key and generations.
func (m *Module) syncKeyRecord() {
	self, ok := m.nodes.Get(m.c.NodeID)
	if !ok {
		return
	}
	ki := m.keyInfo()
	f := map[string]any{}
	if self.BoxKey != ki.BoxKey {
		f["boxKey"] = ki.BoxKey
	}
	if self.KeyGen != ki.Gen {
		f["keyGen"] = ki.Gen
	}
	if self.KeyID != ki.ID {
		f["keyId"] = ki.ID
	}
	if self.KeyCurrent != ki.Current {
		f["keyCurrent"] = ki.Current
	}
	if len(f) > 0 {
		_, _ = m.nodes.Collection().PatchLive(self.ID, f)
	}
}

// reseal runs every module's re-seal step.
func (m *Module) reseal(ctx context.Context, shared bool) (core.ResealStats, error) {
	var total core.ResealStats
	for _, mod := range m.c.Modules() {
		r, ok := mod.(core.Resealer)
		if !ok {
			continue
		}
		s, err := r.Reseal(ctx, shared)
		total = total.Add(s)
		if err != nil {
			return total, fmt.Errorf("%s: %w", mod.Name(), err)
		}
	}
	return total, nil
}

// resealLocal re-seals this server's local values once the rotation is done.
func (m *Module) resealLocal(ctx context.Context, st rotationState) {
	cur, _ := m.c.Keys.Current()
	if st.rank() < rankOf(phaseDone) || st.Gen != cur {
		return
	}
	self, ok := m.nodes.Get(m.c.NodeID)
	if !ok || self.KeyResealed >= cur {
		return
	}
	stats, err := m.reseal(ctx, false)
	if err != nil {
		m.log.Warn("re-sealing local values", "err", err)
		return
	}
	m.log.Info("re-sealed local values with the new master key", "generation", cur, "values", stats.Resealed, "failed", stats.Failed)
	_, _ = m.nodes.Collection().PatchLive(self.ID, map[string]any{"keyResealed": cur})
}

// isKeyCoordinator: the online server with the lowest id among those that
// support rotation coordinates it.
func (m *Module) isKeyCoordinator() bool {
	best := ""
	for _, n := range m.nodes.List() {
		if n.BoxKey == "" || !m.nodes.IsOnline(n.ID) {
			continue
		}
		if best == "" || n.ID < best {
			best = n.ID
		}
	}
	return best == m.c.NodeID
}

func tooOld(all []nodes.Node) []nodes.Node {
	var out []nodes.Node
	for _, n := range all {
		if n.BoxKey == "" {
			out = append(out, n)
		}
	}
	return out
}

func names(ns []nodes.Node) string {
	var s []string
	for _, n := range ns {
		s = append(s, n.Name)
	}
	sort.Strings(s)
	return strings.Join(s, ", ")
}

func holds(n nodes.Node, st rotationState) bool { return n.KeyGen == st.Gen && n.KeyID == st.KeyID }

func switchedTo(n nodes.Node, st rotationState) bool { return holds(n, st) && n.KeyCurrent == st.Gen }

// startBlocker says why a rotation cannot start now ("" = it can).
func (m *Module) startBlocker(all []nodes.Node) string {
	if old := tooOld(all); len(old) > 0 {
		return "update every server first: " + names(old) + " run a Cloudify version without key rotation"
	}
	if m.UpdateBusy != nil {
		if b := m.UpdateBusy(); b != "" {
			return "waiting for the running update to finish (" + b + "): a server rolling back to an older version could not use a new key"
		}
	}
	return ""
}

// nextGen is a generation number nobody has used: restarts never reuse one.
func (m *Module) nextGen(st rotationState, all []nodes.Node) int {
	n := st.Gen
	if h, _ := m.c.Keys.Highest(); h > n {
		n = h
	}
	for _, x := range all {
		if x.KeyGen > n {
			n = x.KeyGen
		}
	}
	return n + 1
}

func requestIDs(rs []rotationRequest) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return out
}

func (m *Module) coordinateRotation(ctx context.Context, st rotationState, has bool, auth map[int]string) {
	all := m.nodes.List()
	reqs := m.pendingRequests(st)
	cur, _ := m.c.Keys.Current()
	now := time.Now().UTC()
	m.setNote("")
	if has {
		m.healDeliveries(st, all, auth)
	}
	switch {
	case !has || st.finished():
		if has {
			m.cleanUp(st)
		}
		if len(reqs) == 0 || (has && st.Gen != cur) {
			return
		}
		if b := m.startBlocker(all); b != "" {
			m.setNote(b)
			return
		}
		m.startRotation(m.nextGen(st, all), cur, requestIDs(reqs), reqs[len(reqs)-1].Reason, all)
	case st.Phase == phaseDistributing:
		if why := m.restartReason(st, all, reqs); why != "" {
			if b := m.startBlocker(all); b != "" {
				m.setNote(b)
				return
			}
			m.log.Warn("restarting the master key rotation with a new generation", "reason", why)
			m.startRotation(m.nextGen(st, all), st.Floor, append(append([]string{}, st.Requests...), requestIDs(reqs)...), why, all)
			return
		}
		for _, n := range all {
			if !holds(n, st) {
				m.rot.seenKey = ""
				return
			}
		}
		k := fmt.Sprintf("%d/%s", st.Gen, st.KeyID)
		if m.rot.seenKey != k {
			m.rot.seenKey, m.rot.seenAt = k, time.Now()
		}
		if wait := RotationSettle - time.Since(m.rot.seenAt); wait > 0 {
			time.AfterFunc(wait, m.kickRotation)
			return
		}
		if err := m.savePhase(st.Gen, phaseSwitched, phaseRec{KeyID: st.KeyID, At: now, By: m.c.NodeID}); err != nil {
			m.log.Warn("key rotation switch", "err", err)
			return
		}
		m.log.Info("every server holds the new master key; switching", "generation", st.Gen)
		m.kickRotation()
	case st.Phase == phaseSwitched:
		for _, n := range all {
			if !switchedTo(n, st) {
				return
			}
		}
		if err := m.savePhase(st.Gen, phaseDone, phaseRec{KeyID: st.KeyID, At: now, By: m.c.NodeID}); err != nil {
			m.log.Warn("key rotation done", "err", err)
			return
		}
		m.log.Info("every server uses the new master key; the old one no longer signs anything", "generation", st.Gen)
		m.kickRotation()
	case st.Phase == phaseDone:
		// Whoever coordinates now re-seals (idempotent: values already at
		// the current generation are skipped).
		if st.Gen != cur {
			return
		}
		stats, err := m.reseal(ctx, true)
		if err != nil {
			m.log.Warn("re-sealing values after key rotation", "err", err)
			return
		}
		if err := m.savePhase(st.Gen, phaseResealed, phaseRec{KeyID: st.KeyID, At: time.Now().UTC(), By: m.c.NodeID, Reseal: &stats}); err != nil {
			m.log.Warn("key rotation re-seal", "err", err)
			return
		}
		lvl := m.log.Info
		if stats.Failed > 0 {
			lvl = m.log.Warn
		}
		lvl("re-sealed stored values with the new master key", "generation", st.Gen, "values", stats.Resealed, "failed", stats.Failed)
		m.kickRotation()
	}
}

// restartReason says why a rotation still distributing must start over with
// a new generation number ("" = it continues).
func (m *Module) restartReason(st rotationState, all []nodes.Node, reqs []rotationRequest) string {
	if len(reqs) > 0 {
		return "new request: " + reqs[len(reqs)-1].Reason
	}
	member := map[string]bool{}
	for _, n := range all {
		member[n.ID] = true
		if n.KeyGen == st.Gen && n.KeyID != st.KeyID {
			return fmt.Sprintf("server %s holds a different key for generation %d (two rotations started at once)", n.Name, st.Gen)
		}
	}
	ds, _ := store.NewCollection[keyDelivery](m.c.Store, colDelivery).List()
	mine := false
	for _, d := range ds {
		if d.Gen != st.Gen || d.KeyID != st.KeyID {
			continue
		}
		if !member[d.Node] {
			return "a server that received the new key was removed"
		}
		mine = mine || d.Node == m.c.NodeID
	}
	if _, id, ok := m.c.Keys.Key(st.Gen); ok && id != st.KeyID {
		return fmt.Sprintf("this server holds a different key for generation %d", st.Gen)
	} else if !ok && !mine {
		return "the coordinator cannot get the new key (two rotations started at once)"
	}
	return ""
}

// startRotation generates generation gen and delivers it to every server.
func (m *Module) startRotation(gen, floor int, requests []string, reason string, all []nodes.Node) {
	key := keyring.Generate()
	kid := keyring.KeyID(key)
	for _, n := range all {
		if err := m.deliver(n, gen, kid, key); err != nil {
			m.log.Warn("key rotation delivery", "node", n.ID, "err", err)
			return
		}
	}
	if err := m.c.Keys.AddPending(gen, key); err != nil {
		m.log.Warn("key rotation", "err", err)
		return
	}
	r := phaseRec{KeyID: kid, At: time.Now().UTC(), By: m.c.NodeID, Floor: floor, Reason: reason, Requests: requests}
	if err := m.savePhase(gen, phaseDistributing, r); err != nil {
		m.log.Warn("key rotation", "err", err)
		return
	}
	m.log.Info("master key rotation started", "generation", gen, "servers", len(all), "reason", reason)
	m.kickRotation()
}

// healDeliveries gives every server the generations it lacks, up to the
// followed one, in any phase: a server that joined through one without the
// new key, or came back from an old disk image, catches up. Only keys the
// rotation records name are delivered.
func (m *Module) healDeliveries(st rotationState, all []nodes.Node, auth map[int]string) {
	held := m.c.Keys.Held()
	col := store.NewCollection[keyDelivery](m.c.Store, colDelivery)
	for _, n := range all {
		if n.BoxKey == "" {
			continue
		}
		for g := max(n.KeyGen, 1) + 1; g <= st.Gen; g++ {
			kid, ok := held[g]
			if !ok || auth[g] != kid {
				continue
			}
			if d, ok, _ := col.Get(deliveryID(g, kid, n.ID)); ok && d.BoxKey == n.BoxKey {
				continue
			}
			key, _, _ := m.c.Keys.Key(g)
			if err := m.deliver(n, g, kid, key); err != nil {
				m.log.Warn("key rotation delivery", "node", n.ID, "err", err)
			}
		}
	}
}

// cleanUp drops what a finished rotation no longer needs: the requests it
// served and deliveries of older generations (healing re-creates any a
// server still lacks).
func (m *Module) cleanUp(st rotationState) {
	reqs := store.NewCollection[rotationRequest](m.c.Store, colRequests)
	for _, id := range st.Requests {
		if _, ok, _ := reqs.Get(id); ok {
			_ = reqs.Delete(id)
		}
	}
	col := store.NewCollection[keyDelivery](m.c.Store, colDelivery)
	l, _ := col.List()
	for _, d := range l {
		if d.Gen < st.Gen {
			_ = col.Delete(deliveryID(d.Gen, d.KeyID, d.Node))
		}
	}
}

// joinKeyGuard refuses joiners that know only one master key (older
// versions) once the cluster has more than one generation or is rotating.
func (m *Module) joinKeyGuard(req JoinRequest) error {
	if req.KeyGenerations {
		return nil
	}
	if rotated, busy := m.Rotated(); rotated || busy != "" {
		return api.Conflict("this server runs an older Cloudify version than the cluster, which rotated its master key; install the cluster's version and join again")
	}
	return nil
}

// KeyServer is a server a rotation waits for.
type KeyServer struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// KeyRotationStatus is the master key rotation state for the API and CLI.
type KeyRotationStatus struct {
	// Generation is the key generation this server seals and signs with.
	Generation int `json:"generation"`
	// Phase: idle (never rotated), requested, distributing, switching,
	// resealing or done.
	Phase      string            `json:"phase"`
	Target     int               `json:"target,omitempty"`
	Reason     string            `json:"reason,omitempty"`
	StartedAt  *time.Time        `json:"startedAt,omitempty"`
	FinishedAt *time.Time        `json:"finishedAt,omitempty"`
	Waiting    []KeyServer       `json:"waiting,omitempty"`
	Resealed   bool              `json:"resealed"`
	Reseal     *core.ResealStats `json:"reseal,omitempty"`
	Warning    string            `json:"warning,omitempty"`
	Message    string            `json:"message,omitempty"`
}

// KeyStatus reports the rotation state (no key material).
func (m *Module) KeyStatus() KeyRotationStatus {
	cur, _ := m.c.Keys.Current()
	out := KeyRotationStatus{Generation: cur, Phase: "idle"}
	all := m.nodes.List()
	st, has, _ := m.loadRotation()
	reqs := m.pendingRequests(st)
	wait := func(n nodes.Node, why string) {
		out.Waiting = append(out.Waiting, KeyServer{ID: n.ID, Name: n.Name, Reason: why})
	}
	if has {
		out.Target, out.Reason = st.Gen, st.Reason
		t := st.Started
		out.StartedAt = &t
		switch st.Phase {
		case phaseDistributing:
			out.Phase = "distributing"
			for _, n := range all {
				if !holds(n, st) {
					wait(n, "has not received the new key yet (offline?)")
				}
			}
		case phaseSwitched:
			out.Phase = "switching"
			for _, n := range all {
				if !switchedTo(n, st) {
					wait(n, "has not switched to the new key yet")
				}
			}
		case phaseDone:
			out.Phase = "resealing"
		default:
			out.Phase, out.Resealed = "done", true
			r := st.Reseal
			out.Reseal = &r
			t := st.Finished
			out.FinishedAt = &t
			for _, n := range all {
				if n.KeyResealed < st.Gen {
					out.Resealed = false
					wait(n, "has not re-sealed its own stored values yet")
				}
			}
			if r.Failed > 0 {
				out.Warning = fmt.Sprintf("%d stored values could not be opened to re-seal them; they keep their old key (see the coordinator's log)", r.Failed)
			}
		}
	}
	if len(reqs) > 0 {
		if !has || st.finished() {
			out.Phase, out.Reason = "requested", reqs[len(reqs)-1].Reason
		} else {
			out.Message = "another rotation was requested (" + reqs[len(reqs)-1].Reason + "); it follows"
		}
		for _, n := range tooOld(all) {
			wait(n, "runs a Cloudify version without key rotation: update it")
		}
	}
	m.rot.infoMu.Lock()
	for _, s := range []string{m.rot.note, m.rot.conflict} {
		if s != "" {
			out.Message = strings.TrimPrefix(out.Message+"; "+s, "; ")
		}
	}
	m.rot.infoMu.Unlock()
	return out
}

func (m *Module) handleKeyStatus(w http.ResponseWriter, r *http.Request) error {
	api.OK(w, map[string]any{"keys": m.KeyStatus()})
	return nil
}

// handleRotateKeys starts a master key rotation (owners only, audited).
func (m *Module) handleRotateKeys(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	if p == nil || !p.Owner {
		return api.E(http.StatusForbidden, "owner_only", "only an owner can rotate the cluster's master key")
	}
	if b := m.startBlocker(m.nodes.List()); b != "" {
		return api.E(http.StatusConflict, "rotation_blocked", "%s", b)
	}
	if st, has, _ := m.loadRotation(); has && !st.finished() {
		return api.E(http.StatusConflict, "rotation_in_progress", "a master key rotation is already in progress").WithDetails(m.KeyStatus())
	}
	if err := m.RequestRotation("requested by " + p.Username); err != nil {
		return err
	}
	m.c.Audit(r, "cluster.keys.rotate", "*", nil)
	api.OK(w, map[string]any{"keys": m.KeyStatus()})
	return nil
}
