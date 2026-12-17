package cluster

// Master key rotation.
//
// A removed server is refused by the others, but it still holds the master
// key: with it, it could sign session tokens and mesh packets, and open any
// sealed value it gets hold of later. Rotating replaces the key everywhere
// else, in four phases recorded in one replicated document (key_rotation/state):
//
//  1. distributing: the coordinator generates generation N+1 and, for every
//     server that is not removed, stores the key sealed to that server's box
//     key (key_deliveries, nacl box SealAnonymous). Each server opens its own
//     copy, keeps it as "pending" (Verify accepts it; nothing is sealed or
//     signed with it yet) and reports in its node record that it holds it.
//     A server that is offline catches up when it reconnects; the rotation
//     waits for it. The removed server's copy is never written.
//  2. switched: once every server holds N+1, the coordinator switches; each
//     server makes N+1 current (seals and signs with it) and reports so.
//     Verify accepts N and N+1 meanwhile, so nothing breaks while servers
//     switch one by one.
//  3. done: once every server uses N+1, generation N stops verifying anything
//     (everyone signs in again once). It stays for opening old data.
//  4. re-sealed: the coordinator re-seals every replicated sealed value with
//     N+1 (core.Resealer), each server its own local ones.
//
// The coordinator is the online server with the lowest id among those that
// support rotation. Everything it does is idempotent, so another server can
// take over after a crash, and a race between two coordinators resolves to one
// rotation (the state is a single last-writer-wins field; servers follow
// whatever it says, and a pending key is replaced freely because nothing was
// ever sealed or signed with it).

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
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
	colKeyRotation = "key_rotation"
	colKeyDelivery = "key_deliveries"

	phaseDistributing = "distributing"
	phaseSwitched     = "switched"
	phaseDone         = "done"
)

// RotationSettle is how long the coordinator waits, after it first sees a
// rotation in its current form with every server holding the key, before it
// switches: a rotation started at the same moment elsewhere replicates first.
var RotationSettle = 3 * time.Second

// RotationTick is how often servers look at the rotation without a change.
var RotationTick = 5 * time.Second

// rotationState is the replicated progress. It is stored as one field: fields
// are separate last-writer-wins registers, and two rotations must never mix.
type rotationState struct {
	Gen        int              `json:"gen"`
	KeyID      string           `json:"keyId"`
	Phase      string           `json:"phase"`
	Request    string           `json:"request,omitempty"` // the request it serves
	Reason     string           `json:"reason,omitempty"`
	StartedAt  time.Time        `json:"startedAt"`
	StartedBy  string           `json:"startedBy"`
	SwitchedAt time.Time        `json:"switchedAt,omitzero"`
	DoneAt     time.Time        `json:"doneAt,omitzero"`
	DoneBy     string           `json:"doneBy,omitempty"`
	Resealed   bool             `json:"resealed,omitempty"`
	ResealedAt time.Time        `json:"resealedAt,omitzero"`
	Reseal     core.ResealStats `json:"reseal"`
}

func (s rotationState) finished() bool { return s.Phase == phaseDone && s.Resealed }

// rotationRequest asks for a rotation (a server was removed, or an owner
// asked). A new request during distribution restarts it with a fresh key: the
// server removed since may have received the pending one.
type rotationRequest struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	By     string    `json:"by"` // node that recorded it
	Reason string    `json:"reason"`
}

// keyDelivery is a new key generation sealed to one server's box key.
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

func deliveryID(gen int, kid, node string) string { return fmt.Sprintf("%d.%s.%s", gen, kid, node) }

type rotator struct {
	mu   sync.Mutex // one tick at a time
	kick chan struct{}
	// settle tracking (coordinator)
	seenKey string
	seenAt  time.Time

	infoMu   sync.Mutex
	note     string // why the coordinator waits
	conflict string // this server's key disagrees with the cluster's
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
		m.log.Error("master key rotation", "problem", s)
	}
}

// keyInfo is what this server publishes in its node record.
func (m *Module) keyInfo() nodes.KeyInfo {
	cur, id := m.c.Keys.Current()
	ki := nodes.KeyInfo{Gen: cur, ID: id, Current: cur}
	if m.box != nil {
		ki.BoxKey = base64.StdEncoding.EncodeToString(m.box.Public[:])
	}
	if pg, pid := m.c.Keys.Pending(); pg != 0 {
		ki.Gen, ki.ID = pg, pid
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
			if c.Col != colKeyRotation && c.Col != colKeyDelivery && c.Col != "nodes" {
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

func (m *Module) loadRotation() (rotationState, bool) {
	var d struct {
		S *rotationState `json:"s"`
	}
	raw, ok, _ := m.c.Store.GetRaw(colKeyRotation, "state")
	if !ok || json.Unmarshal(raw, &d) != nil || d.S == nil || d.S.Gen < 2 {
		return rotationState{}, false
	}
	return *d.S, true
}

func (m *Module) saveRotation(st rotationState) error {
	return m.c.Store.Put(colKeyRotation, "state", map[string]any{"s": st})
}

func (m *Module) loadRequest() (rotationRequest, bool) {
	var d struct {
		R *rotationRequest `json:"r"`
	}
	raw, ok, _ := m.c.Store.GetRaw(colKeyRotation, "request")
	if !ok || json.Unmarshal(raw, &d) != nil || d.R == nil || d.R.ID == "" {
		return rotationRequest{}, false
	}
	return *d.R, true
}

// RequestRotation asks for a master key rotation. The coordinator starts it
// as soon as every server supports rotation.
func (m *Module) RequestRotation(reason string) error {
	req := rotationRequest{ID: ids.New(), At: time.Now().UTC(), By: m.c.NodeID, Reason: reason}
	if err := m.c.Store.Put(colKeyRotation, "request", map[string]any{"r": req}); err != nil {
		return err
	}
	m.log.Info("master key rotation requested", "reason", reason)
	m.kickRotation()
	return nil
}

func (m *Module) rotationTick(ctx context.Context) {
	m.rot.mu.Lock()
	defer m.rot.mu.Unlock()
	st, has := m.loadRotation()
	if has {
		m.followRotation(st)
	}
	m.syncKeyRecord()
	if has {
		m.resealLocal(ctx, st)
	}
	if m.isKeyCoordinator() {
		m.coordinateRotation(ctx, st, has)
	} else {
		m.setNote("")
	}
}

// followRotation brings this server's keyring in line with the state.
func (m *Module) followRotation(st rotationState) {
	keys := m.c.Keys
	cur, curID := keys.Current()
	m.setConflict("")
	switch {
	case st.Gen == cur+1:
		// A rotation past cur exists, so the one to cur finished everywhere.
		_ = keys.Settle(cur)
		if pg, pid := keys.Pending(); pg != st.Gen || pid != st.KeyID {
			key, err := m.openDelivery(st.Gen, st.KeyID)
			if err != nil {
				if !errors.Is(err, errNotDelivered) {
					m.setConflict(err.Error())
				}
				return
			}
			if err := keys.AddPending(st.Gen, key); err != nil {
				m.setConflict(err.Error())
				return
			}
			m.log.Info("received the new master key", "generation", st.Gen)
		}
		if st.Phase != phaseDistributing {
			if err := keys.Promote(st.Gen); err != nil {
				m.setConflict(err.Error())
				return
			}
			m.log.Info("now sealing and signing with the new master key", "generation", st.Gen)
		}
	case st.Gen == cur && st.KeyID != curID:
		m.setConflict(fmt.Sprintf("this server uses another key for generation %d than the cluster's rotation; rotate again once every server is online", cur))
	case st.Gen == cur && st.Phase == phaseDone:
		_ = keys.Settle(cur)
	case st.Gen > cur+1:
		m.setConflict(fmt.Sprintf("this server holds key generation %d but the cluster is at %d; it missed a rotation (remove it and join it again)", cur, st.Gen))
	}
}

var errNotDelivered = errors.New("the new key has not reached this server yet")

func (m *Module) openDelivery(gen int, kid string) ([]byte, error) {
	d, ok, err := store.NewCollection[keyDelivery](m.c.Store, colKeyDelivery).Get(deliveryID(gen, kid, m.c.NodeID))
	if err != nil || !ok {
		return nil, errNotDelivered
	}
	sealed, err := base64.StdEncoding.DecodeString(d.Sealed)
	if err != nil {
		return nil, errors.New("the new key delivered to this server is damaged")
	}
	plain, ok := box.OpenAnonymous(nil, sealed, &m.box.Public, &m.box.Private)
	if !ok {
		return nil, errNotDelivered // sealed to an older box key: the coordinator re-delivers
	}
	var p deliveryPayload
	if err := json.Unmarshal(plain, &p); err != nil || p.Gen != gen || p.KeyID != kid || keyring.KeyID(p.Key) != kid {
		return nil, errors.New("the new key delivered to this server does not match the rotation")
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
	return store.NewCollection[keyDelivery](m.c.Store, colKeyDelivery).Put(deliveryID(gen, kid, n.ID), d)
}

// pruneDeliveries deletes deliveries keep refuses (old or abandoned keys).
func (m *Module) pruneDeliveries(keep func(keyDelivery) bool) {
	col := store.NewCollection[keyDelivery](m.c.Store, colKeyDelivery)
	l, _ := col.List()
	for _, d := range l {
		if !keep(d) {
			_ = col.Delete(deliveryID(d.Gen, d.KeyID, d.Node))
		}
	}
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
	if st.Phase != phaseDone || st.Gen != cur {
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

func (m *Module) coordinateRotation(ctx context.Context, st rotationState, has bool) {
	all := m.nodes.List()
	req, hasReq := m.loadRequest()
	newReq := hasReq && (!has || req.ID != st.Request)
	cur, _ := m.c.Keys.Current()
	now := time.Now().UTC()
	m.setNote("")
	switch {
	case !has || st.finished():
		if !newReq || (has && st.Gen != cur) {
			return
		}
		if old := tooOld(all); len(old) > 0 {
			m.setNote("waiting for every server to be updated: " + names(old) + " run a Cloudify version without key rotation")
			return
		}
		m.startRotation(cur+1, req, all)
	case st.Phase == phaseDistributing:
		if newReq {
			switching := false
			for _, n := range all {
				switching = switching || n.KeyCurrent >= st.Gen
			}
			if !switching { // otherwise finish this one, then rotate again
				m.startRotation(st.Gen, req, all) // restart with a fresh key
				return
			}
		}
		m.healDeliveries(st, all)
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
		st.Phase, st.SwitchedAt = phaseSwitched, now
		if err := m.saveRotation(st); err != nil {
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
		st.Phase, st.DoneAt, st.DoneBy = phaseDone, now, m.c.NodeID
		if err := m.saveRotation(st); err != nil {
			m.log.Warn("key rotation done", "err", err)
			return
		}
		m.log.Info("every server uses the new master key; the old one no longer signs anything", "generation", st.Gen)
		m.kickRotation()
	case st.Phase == phaseDone && !st.Resealed:
		if st.Gen != cur || (st.DoneBy != m.c.NodeID && m.nodes.IsOnline(st.DoneBy)) {
			return
		}
		stats, err := m.reseal(ctx, true)
		if err != nil {
			m.log.Warn("re-sealing values after key rotation", "err", err)
			return
		}
		st.Resealed, st.ResealedAt, st.Reseal = true, time.Now().UTC(), stats
		if err := m.saveRotation(st); err != nil {
			m.log.Warn("key rotation re-seal", "err", err)
			return
		}
		m.log.Info("re-sealed stored values with the new master key", "generation", st.Gen, "values", stats.Resealed, "failed", stats.Failed)
		m.pruneDeliveries(func(keyDelivery) bool { return false })
	}
}

// startRotation generates generation gen and delivers it to every server.
func (m *Module) startRotation(gen int, req rotationRequest, all []nodes.Node) {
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
	st := rotationState{Gen: gen, KeyID: kid, Phase: phaseDistributing, Request: req.ID, Reason: req.Reason,
		StartedAt: time.Now().UTC(), StartedBy: m.c.NodeID}
	if err := m.saveRotation(st); err != nil {
		m.log.Warn("key rotation", "err", err)
		return
	}
	m.pruneDeliveries(func(d keyDelivery) bool { return d.Gen == gen && d.KeyID == kid })
	m.log.Info("master key rotation started", "generation", gen, "servers", len(all), "reason", req.Reason)
	m.kickRotation()
}

// healDeliveries seals the pending key to servers that lack a usable copy
// (joined during the rotation, or their box key changed).
func (m *Module) healDeliveries(st rotationState, all []nodes.Node) {
	key, kid, ok := m.c.Keys.Key(st.Gen)
	if !ok || kid != st.KeyID {
		return
	}
	col := store.NewCollection[keyDelivery](m.c.Store, colKeyDelivery)
	for _, n := range all {
		if n.BoxKey == "" || holds(n, st) {
			continue
		}
		if d, ok, _ := col.Get(deliveryID(st.Gen, st.KeyID, n.ID)); ok && d.BoxKey == n.BoxKey {
			continue
		}
		if err := m.deliver(n, st.Gen, st.KeyID, key); err != nil {
			m.log.Warn("key rotation delivery", "node", n.ID, "err", err)
		}
	}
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
	Message    string            `json:"message,omitempty"`
}

// KeyStatus reports the rotation state (no key material).
func (m *Module) KeyStatus() KeyRotationStatus {
	cur, _ := m.c.Keys.Current()
	out := KeyRotationStatus{Generation: cur, Phase: "idle"}
	all := m.nodes.List()
	st, has := m.loadRotation()
	req, hasReq := m.loadRequest()
	wait := func(n nodes.Node, why string) {
		out.Waiting = append(out.Waiting, KeyServer{ID: n.ID, Name: n.Name, Reason: why})
	}
	if has {
		out.Target, out.Reason = st.Gen, st.Reason
		t := st.StartedAt
		out.StartedAt = &t
		switch {
		case st.Phase == phaseDistributing:
			out.Phase = "distributing"
			for _, n := range all {
				if !holds(n, st) {
					wait(n, "has not received the new key yet (offline?)")
				}
			}
		case st.Phase == phaseSwitched:
			out.Phase = "switching"
			for _, n := range all {
				if !switchedTo(n, st) {
					wait(n, "has not switched to the new key yet")
				}
			}
		case !st.Resealed:
			out.Phase = "resealing"
		default:
			out.Phase = "done"
			out.Resealed = true
			r := st.Reseal
			out.Reseal = &r
			if !st.ResealedAt.IsZero() {
				t := st.ResealedAt
				out.FinishedAt = &t
			}
			for _, n := range all {
				if n.KeyResealed < st.Gen {
					out.Resealed = false
					wait(n, "has not re-sealed its own stored values yet")
				}
			}
		}
	}
	if hasReq && (!has || req.ID != st.Request) {
		if !has || st.finished() {
			out.Phase, out.Reason = "requested", req.Reason
		} else {
			out.Message = "another rotation was requested (" + req.Reason + "); it follows this one"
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
	if old := tooOld(m.nodes.List()); len(old) > 0 {
		return api.E(http.StatusConflict, "servers_too_old",
			"update every server first: %s run a Cloudify version without key rotation", names(old))
	}
	if st, has := m.loadRotation(); has && !st.finished() {
		return api.E(http.StatusConflict, "rotation_in_progress", "a master key rotation is already in progress").WithDetails(m.KeyStatus())
	}
	if err := m.RequestRotation("requested by " + p.Username); err != nil {
		return err
	}
	m.c.Audit(r, "cluster.keys.rotate", "*", nil)
	api.OK(w, map[string]any{"keys": m.KeyStatus()})
	return nil
}
