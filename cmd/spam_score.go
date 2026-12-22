package main

import (
	"net/http"

	"github.com/knadh/listmonk/internal/antipromo"
	"github.com/knadh/listmonk/models"
	"github.com/labstack/echo/v4"
)

type spamScoreReq struct {
	Subject     string `json:"subject"`
	Body        string `json:"body"`
	ContentType string `json:"content_type"`
}

// GetSpamScore scores the given subject and body by the spam trigger phrases
// in them. Nothing is saved, so content can be scored while it is written.
func (a *App) GetSpamScore(c echo.Context) error {
	var req spamScoreReq
	if err := c.Bind(&req); err != nil {
		return err
	}

	// Markdown is scored as the HTML that is sent, without its link addresses.
	if req.ContentType == models.CampaignContentTypeMarkdown {
		camp := models.Campaign{Body: req.Body}
		out, err := camp.ConvertContent(models.CampaignContentTypeMarkdown, models.CampaignContentTypeHTML)
		if err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		req.Body = out
	}

	isHTML := req.ContentType != models.CampaignContentTypePlain
	return c.JSON(http.StatusOK, okResp{antipromo.DefaultScorer().Score(req.Subject, req.Body, isHTML)})
}
