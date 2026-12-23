package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/teamva-ai/teamva/server/internal/domain"
	"github.com/teamva-ai/teamva/server/internal/relay"
)

type RelayController interface {
	Status() relay.PublicStatus
	Update(relay.Config) (relay.PublicStatus, error)
}

type RelayView struct {
	relay.PublicStatus
	CanManage bool `json:"can_manage"`
}

func (a *API) getRelayConfig(c *gin.Context) {
	view := RelayView{}
	if a.relay != nil {
		view.PublicStatus = a.relay.Status()
		view.CanManage = !IsRemoteAccess(c.Request)
	}
	respond(c, http.StatusOK, view, 0)
}

func (a *API) updateRelayConfig(c *gin.Context) {
	if IsRemoteAccess(c.Request) {
		respondError(c, domain.Forbidden("local_access_required", "Configure the E2E relay from the local host"))
		return
	}
	if a.relay == nil {
		respondError(c, domain.Invalid("E2E relay configuration is not supported by this server"))
		return
	}
	var request relay.Config
	if !bindJSON(c, &request) {
		return
	}
	status, err := a.relay.Update(request)
	if err != nil {
		respondError(c, domain.Invalid(err.Error()))
		return
	}
	a.audit(c, authenticatedUser(c).ID, "relay.updated", map[string]any{
		"enabled":   status.Enabled,
		"tunnel_id": status.TunnelID,
	})
	respond(c, http.StatusOK, RelayView{PublicStatus: status, CanManage: true}, 0)
}
