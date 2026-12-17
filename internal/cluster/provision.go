package cluster

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/store"
)

// Join tokens come in two shapes:
//   - one-time join commands (default: single use, up to 24 hours), and
//   - provider setup scripts: reusable (N servers or unlimited), valid for up
//     to 90 days, revocable, optionally requiring approval of each server.
// A setup script is pasted into a hosting provider's "custom script" /
// cloud-init field. It only installs a first-boot service that installs
// Cloudify and joins once the new system is up, so it works whether the
// provider runs it inside the installer (chroot), at first boot, or as
// cloud-init user data.

// Limits.
const (
	maxOneTimeMinutes   = 24 * 60
	maxProvisionMinutes = 90 * 24 * 60
	unlimitedUses       = -1
)

// JoinRequest states for servers waiting for approval.
const (
	JoinPending  = "pending"
	JoinApproved = "approved"
	JoinDenied   = "denied"
)

// PendingJoin is a server that used an approval-required token.
type PendingJoin struct {
	ID        string    `json:"id"` // node id
	Name      string    `json:"name"`
	TokenID   string    `json:"tokenId"`
	TokenName string    `json:"tokenName,omitempty"`
	IP        string    `json:"ip,omitempty"`
	Addresses []string  `json:"addresses,omitempty"`
	CPU       string    `json:"cpu,omitempty"`
	MemoryMB  int       `json:"memoryMB,omitempty"`
	OS        string    `json:"os,omitempty"`
	PublicKey string    `json:"publicKey,omitempty"` // must match on the approved retry
	State     string    `json:"state"`
	CreatedAt time.Time `json:"createdAt"`
	DecidedBy string    `json:"decidedBy,omitempty"`
	DecidedAt time.Time `json:"decidedAt,omitzero"`
}

func (m *Module) joinRequests() store.Collection[PendingJoin] {
	return store.NewCollection[PendingJoin](m.c.Store, "join_requests")
}

// usesLeft reports remaining uses (-1 = unlimited).
func (jt *JoinToken) usesLeft() int {
	switch {
	case jt.MaxUses == unlimitedUses:
		return -1
	case jt.MaxUses <= 0: // single use (also tokens from before MaxUses existed)
		if jt.UsedAt != nil {
			return 0
		}
		return 1
	default:
		return max(jt.MaxUses-jt.Uses, 0)
	}
}

func (jt *JoinToken) active(now time.Time) bool {
	return !jt.Revoked && now.Before(jt.ExpiresAt) && jt.usesLeft() != 0
}

func (m *Module) handleCreateToken(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		ExpiresInMinutes int    `json:"expiresInMinutes"`
		MaxUses          int    `json:"maxUses"` // 0 = 1; -1 = unlimited
		RequireApproval  bool   `json:"requireApproval"`
		Name             string `json:"name"`
		Script           bool   `json:"script"` // provider setup script
	}
	_ = api.Decode(r, &in)
	limit := maxOneTimeMinutes
	if in.Script {
		limit = maxProvisionMinutes
		if in.ExpiresInMinutes <= 0 {
			in.ExpiresInMinutes = 7 * 24 * 60
		}
	} else if in.ExpiresInMinutes <= 0 {
		in.ExpiresInMinutes = 60
	}
	if in.ExpiresInMinutes > limit {
		if in.Script {
			return api.BadRequest("setup scripts can be valid for at most 90 days")
		}
		return api.BadRequest("join commands can last at most 24 hours; use a setup script for longer")
	}
	if in.MaxUses < unlimitedUses || in.MaxUses > 1000 {
		return api.BadRequest("maxUses must be 1-1000, or -1 for unlimited")
	}
	if !in.Script && in.MaxUses != 0 && in.MaxUses != 1 {
		return api.BadRequest("one-time join commands are single use; use a setup script for several servers")
	}
	name := strings.TrimSpace(in.Name)
	if len(name) > 60 {
		name = name[:60]
	}
	tok := ids.Secret(JoinTokenPrefix, 20)
	jt := JoinToken{ID: tokenID(tok), CreatedBy: authz.From(r.Context()).UserID, CreatedAt: time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(time.Duration(in.ExpiresInMinutes) * time.Minute),
		MaxUses:   in.MaxUses, RequireApproval: in.RequireApproval, Name: name, Script: in.Script}
	if err := m.tokens.Put(jt.ID, jt); err != nil {
		return err
	}
	url, pin := m.joinFetch(r, tok)
	out := map[string]any{"token": tok, "id": jt.ID, "expiresAt": jt.ExpiresAt, "command": joinCommand(url, pin)}
	if in.Script {
		s := ProvisionScript(url, pin, name)
		out["script"] = s
		out["scriptLength"] = len(s)
		m.c.Audit(r, "cluster.setup_script_create", name, map[string]any{"maxUses": in.MaxUses, "approval": in.RequireApproval, "expiresAt": jt.ExpiresAt})
	}
	api.JSON(w, http.StatusCreated, out)
	return nil
}

// TokenView is a join token without its secret.
type TokenView struct {
	ID              string     `json:"id"`
	Name            string     `json:"name,omitempty"`
	Script          bool       `json:"script"`
	CreatedAt       time.Time  `json:"createdAt"`
	ExpiresAt       time.Time  `json:"expiresAt"`
	MaxUses         int        `json:"maxUses"`
	Uses            int        `json:"uses"`
	Nodes           []string   `json:"nodes,omitempty"`
	RequireApproval bool       `json:"requireApproval,omitempty"`
	Active          bool       `json:"active"`
	Revoked         bool       `json:"revoked,omitempty"`
	LastUsedAt      *time.Time `json:"lastUsedAt,omitempty"`
}

func (m *Module) handleListTokens(w http.ResponseWriter, r *http.Request) error {
	l, err := m.tokens.List()
	if err != nil {
		return err
	}
	now := time.Now()
	out := []TokenView{}
	for _, jt := range l {
		// Expired one-time commands are noise; setup scripts stay listed for a
		// while so their history (which servers used them) remains visible.
		if !jt.Script && !jt.active(now) {
			continue
		}
		if jt.Script && now.Sub(jt.ExpiresAt) > 30*24*time.Hour {
			continue
		}
		uses := jt.Uses
		if jt.MaxUses <= 0 && jt.MaxUses != unlimitedUses && jt.UsedAt != nil {
			uses = 1
		}
		names := []string{}
		for _, id := range jt.Nodes {
			if n, ok := m.nodes.Get(id); ok {
				names = append(names, n.Name)
			} else {
				names = append(names, id)
			}
		}
		out = append(out, TokenView{ID: jt.ID, Name: jt.Name, Script: jt.Script, CreatedAt: jt.CreatedAt, ExpiresAt: jt.ExpiresAt,
			MaxUses: max(jt.MaxUses, -1), Uses: uses, Nodes: names, RequireApproval: jt.RequireApproval,
			Active: jt.active(now), Revoked: jt.Revoked, LastUsedAt: jt.UsedAt})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	api.OK(w, map[string]any{"tokens": out})
	return nil
}

func (m *Module) handleRevokeToken(w http.ResponseWriter, r *http.Request) error {
	id := chi.URLParam(r, "id")
	jt, ok, _ := m.tokens.Get(id)
	if !ok {
		return api.ErrNotFound
	}
	if err := m.tokens.Patch(id, map[string]any{"revoked": true}); err != nil {
		return err
	}
	// Servers still waiting for approval with this token are denied.
	if l, err := m.joinRequests().FindBy("tokenId", id); err == nil {
		for _, p := range l {
			if p.State == JoinPending {
				_ = m.joinRequests().Patch(p.ID, map[string]any{"state": JoinDenied, "decidedBy": authz.From(r.Context()).UserID, "decidedAt": time.Now().UTC()})
			}
		}
	}
	m.c.Audit(r, "cluster.join_token_revoke", jt.Name, nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

func (m *Module) handleListJoinRequests(w http.ResponseWriter, r *http.Request) error {
	l, err := m.joinRequests().List()
	if err != nil {
		return err
	}
	out := []PendingJoin{}
	for _, p := range l {
		if p.State == JoinPending && time.Since(p.CreatedAt) < 7*24*time.Hour {
			p.PublicKey = ""
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	api.OK(w, map[string]any{"requests": out})
	return nil
}

func (m *Module) handleDecideJoin(approve bool) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		id := chi.URLParam(r, "id")
		p, ok, _ := m.joinRequests().Get(id)
		if !ok || p.State != JoinPending {
			return api.ErrNotFound
		}
		state := JoinDenied
		if approve {
			state = JoinApproved
		}
		if err := m.joinRequests().Patch(id, map[string]any{"state": state, "decidedBy": authz.From(r.Context()).UserID, "decidedAt": time.Now().UTC()}); err != nil {
			return err
		}
		m.c.Audit(r, "cluster.join_"+state, p.Name, map[string]any{"node": id, "ip": p.IP})
		api.OK(w, map[string]any{"ok": true, "state": state})
		return nil
	}
}

// approvalGate decides whether a join with an approval-required token may
// proceed. It returns nil when approved, or the error to send (202 while
// pending, 403 when denied).
func (m *Module) approvalGate(r *http.Request, jt *JoinToken, req JoinRequest) error {
	col := m.joinRequests()
	p, ok, _ := col.Get(req.NodeID)
	if ok && p.PublicKey != req.PublicKey {
		return api.Conflict("another server already asked to join with this id")
	}
	if !ok {
		p = PendingJoin{ID: req.NodeID, Name: strings.TrimSpace(req.Name), TokenID: jt.ID, TokenName: jt.Name, IP: requestIP(r),
			Addresses: req.Addresses, CPU: req.Hardware.CPU.Model, MemoryMB: req.Hardware.MemoryMB, OS: req.Hardware.OS,
			PublicKey: req.PublicKey, State: JoinPending, CreatedAt: time.Now().UTC()}
		if p.Name == "" {
			p.Name = req.NodeID
		}
		if err := col.Put(p.ID, p); err != nil {
			return err
		}
		m.log.Info("server waiting for approval", "node", p.ID, "name", p.Name, "ip", p.IP)
	}
	switch p.State {
	case JoinApproved:
		return nil
	case JoinDenied:
		return api.E(http.StatusForbidden, "join_denied", "joining this server was denied in the console")
	default:
		return api.E(http.StatusAccepted, "approval_pending", "waiting for approval in the console (Nodes)")
	}
}

// requestIP is shown when approving a join: it must not be what the joining
// machine claims in a header.
func requestIP(r *http.Request) string { return api.ClientIP(r) }

// ProvisionScript is the provider setup script: a POSIX sh script that
// installs a one-shot first-boot service which waits for the network,
// downloads the join installer (retrying) and joins the cluster.
// ProvisionScript is the setup script for url (the join script's address);
// pin, when set, is the key pin curl checks (LAN mode, see joinpin.go).
func ProvisionScript(url, pin, name string) string {
	pinLine := ""
	if pin != "" {
		pinLine = "(umask 077; echo " + shellQuote(pin) + " > /etc/cloudify/setup-pin)\n"
	}
	label := "your Cloudify cluster"
	if name != "" {
		label = strings.Join(strings.Fields(name), " ")
	}
	return fmt.Sprintf(`#!/bin/sh
# Cloudify setup script: installs Cloudify and joins %[1]s
# on first boot. Works inside an installer, at first boot and as cloud-init
# user data. Progress: /var/log/cloudify-setup.log (or: journalctl -u cloudify-setup)
set -e
mkdir -p /etc/cloudify /usr/local/sbin /etc/systemd/system/multi-user.target.wants
(umask 077; echo %[2]s > /etc/cloudify/setup-url)
%[3]scat > /usr/local/sbin/cloudify-setup <<'RUN'
#!/bin/sh
# The log is for root only and never shows the setup URL's token.
(umask 077; touch /var/log/cloudify-setup.log)
chmod 0600 /var/log/cloudify-setup.log
exec >>/var/log/cloudify-setup.log 2>&1
echo "== $(date) Cloudify setup"
[ -s /etc/cloudify/cloudifyd.json ] && { echo "already set up"; exit 0; }
url=$(cat /etc/cloudify/setup-url)
# LAN mode: the script comes from the cluster's peer port, pinned to its key.
copt=""
[ -s /etc/cloudify/setup-pin ] && copt="--pinnedpubkey sha256//$(cat /etc/cloudify/setup-pin) -k"
shown="${url%%/join/*}/join/..."
if ! command -v curl >/dev/null 2>&1; then
  if [ -z "$copt" ] && command -v wget >/dev/null 2>&1; then
    until wget -q -O /root/cloudify-join.sh "$url"; do echo "waiting for $shown"; sleep 15; done
  fi
  [ -s /root/cloudify-join.sh ] || DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 install -y -q curl || { apt-get update -q && DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 install -y -q curl; }
fi
until [ -s /root/cloudify-join.sh ] || curl -fsS $copt --retry 3 -o /root/cloudify-join.sh "$url"; do
  # 410: the script was revoked, used up or expired. Retrying cannot help.
  code=$(curl -s $copt -o /dev/null -w '%%{http_code}' "$url" || true)
  [ "$code" = 410 ] && { echo "this setup script is no longer valid; create a new one in the console"; systemctl disable cloudify-setup.service >/dev/null 2>&1; exit 0; }
  echo "waiting for $shown"; sleep 15
done
if ! bash /root/cloudify-join.sh; then
  if tail -n 20 /var/log/cloudify-setup.log | grep -qiE 'denied|invalid, used or expired'; then
    echo "joining was refused; not retrying"; systemctl disable cloudify-setup.service >/dev/null 2>&1; exit 0
  fi
  exit 1
fi
rm -f /etc/cloudify/setup-url /etc/cloudify/setup-pin /root/cloudify-join.sh
systemctl disable cloudify-setup.service >/dev/null 2>&1 || true
sync
echo "== $(date) done"
RUN
chmod 0755 /usr/local/sbin/cloudify-setup
cat > /etc/systemd/system/cloudify-setup.service <<'UNIT'
[Unit]
Description=Install Cloudify and join the cluster
Wants=network-online.target
After=network-online.target
ConditionFileNotEmpty=!/etc/cloudify/cloudifyd.json
StartLimitIntervalSec=0

[Service]
Type=oneshot
RemainAfterExit=yes
TimeoutStartSec=infinity
ExecStart=/usr/local/sbin/cloudify-setup
Restart=on-failure
RestartSec=60

[Install]
WantedBy=multi-user.target
UNIT
ln -sf ../cloudify-setup.service /etc/systemd/system/multi-user.target.wants/cloudify-setup.service
sync
# Already booted (first-boot hooks, cloud-init): start now. Inside an
# installer chroot this is skipped and the service runs on first boot.
if [ -d /run/systemd/system ] && ! systemd-detect-virt -q --chroot 2>/dev/null && [ -z "${CLOUDIFY_SETUP_NO_START:-}" ]; then
  systemctl daemon-reload
  systemctl start --no-block cloudify-setup.service
fi
exit 0
`, label, shellQuote(url), pinLine)
}
