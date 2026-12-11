package edge

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/cloudflare"
)

// Cloudflare Access in front of an endpoint: visitors sign in with an email
// address (one-time code) and only the listed addresses or @domains get
// through. It needs an API token that may edit Access applications
// ("Account → Access: Apps and Policies → Edit"), and works for endpoints
// served through the Cloudflare tunnel.

// AccessScope is the token permission Cloudflare Access needs.
const AccessScope = "Account → Access: Apps and Policies → Edit"

// syncAccess creates, updates or removes the Access application of an
// endpoint to match ep.AccessEmails (it sets ep.AccessApp).
func (m *Module) syncAccess(ctx context.Context, ep *Endpoint) error {
	if len(ep.AccessEmails) == 0 {
		if ep.AccessApp != "" {
			m.removeAccess(ctx, *ep)
			ep.AccessApp = ""
		}
		return nil
	}
	if ep.Kind != KindHTTP {
		return api.BadRequest("Cloudflare Access works for HTTP endpoints")
	}
	if ep.Mode == ModeDirect {
		return errAccessDirect
	}
	if ep.ZoneID == "" || !m.Configured() {
		return api.BadRequest("Cloudflare Access needs the endpoint to be served through Cloudflare")
	}
	cf, err := m.CF()
	if err != nil {
		return err
	}
	s := m.Settings()
	if ep.AccessApp == "" {
		app, err := cf.CreateAccessApp(ctx, s.AccountID, cloudflare.AccessApp{Name: "Cloudify " + ep.Host + ep.Path, Domain: ep.Host + ep.Path,
			Type: "self_hosted", SessionDuration: "24h"})
		if err != nil {
			return accessErr(err)
		}
		ep.AccessApp = app.ID
	}
	if err := cf.SetAccessPolicy(ctx, s.AccountID, ep.AccessApp, ep.AccessEmails); err != nil {
		return accessErr(err)
	}
	return nil
}

// removeAccess deletes an endpoint's Access application.
func (m *Module) removeAccess(ctx context.Context, ep Endpoint) {
	cf, err := m.CF()
	if err != nil {
		return
	}
	if err := cf.DeleteAccessApp(ctx, m.Settings().AccountID, ep.AccessApp); err != nil {
		m.log.Warn("remove Cloudflare Access application", "endpoint", ep.Host, "err", err)
	}
}

func accessErr(err error) error {
	var ae *cloudflare.APIError
	if errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized) {
		return api.E(http.StatusPreconditionFailed, "cloudflare_scope",
			"the Cloudflare token may not manage Access; add the permission %q to it", AccessScope)
	}
	return fmt.Errorf("cloudflare access: %w", err)
}
