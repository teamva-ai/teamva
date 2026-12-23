package httpapi

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/teamva-ai/teamva/server/internal/domain"
	"github.com/teamva-ai/teamva/server/internal/store"
)

type workbenchOverviewStore interface {
	PersonalWorkspaceOverview(context.Context, string) (store.PersonalWorkspaceOverview, error)
}

func (a *API) getWorkbenchOverview(c *gin.Context) {
	reader, ok := a.store.(workbenchOverviewStore)
	if !ok {
		respondError(c, &domain.Error{
			Code:       "capability_unsupported",
			Message:    "当前存储不支持工作台总览",
			HTTPStatus: http.StatusNotImplemented,
		})
		return
	}
	overview, err := reader.PersonalWorkspaceOverview(c.Request.Context(), authenticatedUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	respond(c, http.StatusOK, overview, 0)
}
