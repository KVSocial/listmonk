package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/knadh/koanf/v2"
	"github.com/knadh/listmonk/internal/antipromo"
	"github.com/knadh/listmonk/internal/auth"
	"github.com/knadh/listmonk/internal/jobs"
	"github.com/knadh/listmonk/internal/llm"
	"github.com/knadh/listmonk/models"
	"github.com/labstack/echo/v4"
)

// jobAntiPromo is the job type that generates a campaign's anti-promo text.
const jobAntiPromo = "anti_promo.generate"

// antiPromo holds the Gmail anti-promo generator. gen is nil when no AI API
// key is configured; the feature then stays visible but can't generate.
type antiPromo struct {
	gen *antipromo.Generator
}

// initJobs starts the background job queue and registers the job types.
// AI settings are read from the [ai] config section, which can also be set
// with environment variables such as LISTMONK_ai__api_key.
func initJobs(ctx context.Context, app *App, ko *koanf.Koanf) *jobs.Queue {
	lo := log.New(os.Stdout, "jobs: ", log.Ldate|log.Ltime|log.Lshortfile)
	// Two workers, so one slow text doesn't hold up another campaign's.
	q := jobs.New(app.queries, jobs.Opt{Workers: 2}, lo)

	ai, err := llm.New(llm.Config{
		BaseURL: ko.String("ai.base_url"),
		APIKey:  ko.String("ai.api_key"),
		Timeout: ko.Duration("ai.timeout"),
	})
	if err != nil {
		lo.Printf("anti-promo text generation is off: %v (set LISTMONK_ai__api_key)", err)
	} else {
		app.antiPromo.gen = antipromo.New(antipromo.Config{
			WriterModel:       ko.String("ai.anti_promo.writer_model"),
			RewriterModel:     ko.String("ai.anti_promo.rewriter_model"),
			TargetWords:       ko.Int("ai.anti_promo.target_words"),
			WriterReasoning:   ko.String("ai.anti_promo.writer_reasoning"),
			RewriterReasoning: ko.String("ai.anti_promo.rewriter_reasoning"),
		}, ai, log.New(os.Stdout, "antipromo: ", log.Ldate|log.Ltime|log.Lshortfile))
	}

	q.Register(jobAntiPromo, jobs.Handler{
		Run:     app.runAntiPromoJob,
		Timeout: 14 * time.Minute,
		OnRetry: func(j jobs.Job, err error) {
			app.setAntiPromoStatus(int(j.RefID.Int64), models.AntiPromoStatusPending, "Retrying after an error: "+err.Error())
		},
		OnFail: func(j jobs.Job, err error) {
			app.setAntiPromoStatus(int(j.RefID.Int64), models.AntiPromoStatusFailed, err.Error())
			app.alertAntiPromoFailed(int(j.RefID.Int64), err)
		},
	})

	go q.Run(ctx)
	return q
}

// runAntiPromoJob generates and saves the anti-promo text of a campaign.
func (a *App) runAntiPromoJob(ctx context.Context, j jobs.Job) error {
	if a.antiPromo.gen == nil {
		return jobs.Permanent(errors.New("no AI API key is set (LISTMONK_ai__api_key)"))
	}

	id := int(j.RefID.Int64)
	camp, err := a.core.GetCampaign(id, "", "")
	if err != nil {
		// The campaign was most likely deleted.
		return jobs.Permanent(err)
	}

	a.setAntiPromoStatus(id, models.AntiPromoStatusRunning, "")

	res, err := a.antiPromo.gen.Generate(ctx, antipromo.Input{
		Subject: camp.Subject,
		Body:    camp.Body,
		Progress: func(p antipromo.Progress) {
			b, _ := json.Marshal(p)
			if _, err := a.queries.SetAntiPromoProgress.Exec(id, b); err != nil {
				a.log.Printf("error saving anti-promo progress of campaign %d: %v", id, err)
			}
		},
	})
	if err != nil {
		// Errors such as a bad key, an unknown model or a disclaimer too long
		// for the word limit won't fix themselves.
		var se *llm.StatusError
		if (errors.As(err, &se) && !se.Temporary()) || errors.Is(err, antipromo.ErrNoRoom) {
			return jobs.Permanent(err)
		}
		return err
	}

	stats, err := json.Marshal(res.Stats)
	if err != nil {
		return err
	}
	if _, err := a.queries.SaveAntiPromo.Exec(id, res.HTML, antiPromoHash(camp), stats); err != nil {
		return err
	}

	a.log.Printf("generated anti-promo text for campaign %d: %d words, %d of %d flagged sentences rewritten",
		id, res.Stats.Words, res.Stats.Rewritten, res.Stats.Flagged)
	return nil
}

func (a *App) setAntiPromoStatus(campID int, status, msg string) {
	if _, err := a.queries.SetAntiPromoStatus.Exec(campID, status, msg); err != nil {
		a.log.Printf("error updating anti-promo status of campaign %d: %v", campID, err)
	}
}

// antiPromoHash identifies the content a text was generated from, so the UI
// can tell when the campaign has changed since.
func antiPromoHash(c models.Campaign) string {
	h := sha256.Sum256([]byte(c.Subject + "\x00" + c.Body))
	return hex.EncodeToString(h[:])
}

// getAntiPromo returns a campaign's anti-promo record, or nil when it has none.
func (a *App) getAntiPromo(campID int) (*models.AntiPromo, error) {
	var out models.AntiPromo
	if err := a.queries.GetAntiPromo.Get(&out, campID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &out, nil
}

type antiPromoResp struct {
	// Configured is false when no AI API key is set.
	Configured bool `json:"configured"`

	*models.AntiPromo

	// Stale is true when the campaign's subject or body changed after the
	// text was generated.
	Stale bool `json:"stale"`

	// ElapsedSeconds is how long the current generation has been running.
	ElapsedSeconds int `json:"elapsed_seconds"`

	// Held is true when the campaign is scheduled (or started) and waits
	// for its text before it sends.
	Held bool `json:"held"`

	// AB holds the A/B test results when the campaign has started.
	AB []models.AntiPromoVariantStats `json:"ab"`
}

func (a *App) antiPromoResp(camp models.Campaign) (antiPromoResp, error) {
	out := antiPromoResp{Configured: a.antiPromo.gen != nil, AB: []models.AntiPromoVariantStats{}}

	ap, err := a.getAntiPromo(camp.ID)
	if err != nil {
		return out, err
	}
	if ap != nil {
		out.AntiPromo = ap
		out.Stale = ap.HTML != "" && ap.SourceHash != antiPromoHash(camp)
		if ap.Status == models.AntiPromoStatusRunning && ap.StartedAt.Valid {
			out.ElapsedSeconds = int(time.Since(ap.StartedAt.Time).Seconds())
		}
	}
	out.Held = camp.AntiPromo && camp.Status == models.CampaignStatusScheduled &&
		(ap == nil || ap.Status != models.AntiPromoStatusReady || ap.HTML == "")

	if camp.AntiPromo && camp.AntiPromoAB && camp.StartedAt.Valid {
		if err := a.queries.GetAntiPromoABStats.Select(&out.AB, camp.ID); err != nil {
			return out, err
		}
	}
	return out, nil
}

// GetCampaignAntiPromo returns a campaign's anti-promo text, its status and,
// for a started A/B test, the results of each half.
func (a *App) GetCampaignAntiPromo(c echo.Context) error {
	id := getID(c)
	if err := a.checkCampaignPerm(auth.PermTypeGet, id, c); err != nil {
		return err
	}

	camp, err := a.core.GetCampaign(id, "", "")
	if err != nil {
		return err
	}

	out, err := a.antiPromoResp(camp)
	if err != nil {
		a.log.Printf("error fetching anti-promo text of campaign %d: %v", id, err)
		return echo.NewHTTPError(http.StatusInternalServerError,
			a.i18n.Ts("globals.messages.errorFetching", "name", "anti-promo", "error", err.Error()))
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// GenerateCampaignAntiPromo queues the (re)generation of a campaign's
// anti-promo text from its saved subject and body.
func (a *App) GenerateCampaignAntiPromo(c echo.Context) error {
	id := getID(c)
	if err := a.checkCampaignPerm(auth.PermTypeManage, id, c); err != nil {
		return err
	}

	if a.antiPromo.gen == nil {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("campaigns.antiPromoNotConfigured"))
	}

	camp, err := a.core.GetCampaign(id, "", "")
	if err != nil {
		return err
	}
	if camp.StartedAt.Valid {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("campaigns.antiPromoStarted"))
	}
	if camp.ContentType == models.CampaignContentTypePlain {
		return echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("campaigns.antiPromoPlain"))
	}

	if err := a.queueAntiPromo(id); err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	out, err := a.antiPromoResp(camp)
	if err != nil {
		return echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return c.JSON(http.StatusOK, okResp{out})
}

// queueAntiPromo marks a campaign's text as waiting and adds a generation
// job. When one is already queued or running, no second job is added.
func (a *App) queueAntiPromo(id int) error {
	if _, err := a.queries.QueueAntiPromo.Exec(id); err != nil {
		a.log.Printf("error queuing anti-promo text of campaign %d: %v", id, err)
		return err
	}
	if _, err := a.jobs.Enqueue(jobAntiPromo, int64(id), nil); err != nil {
		a.log.Printf("error queuing anti-promo job of campaign %d: %v", id, err)
		return err
	}
	return nil
}

// prepareAntiPromo is called when a campaign is scheduled, started or edited
// while scheduled. When its anti-promo text is switched on but missing,
// failed or out of date, it queues a generation. It reports whether the text
// is ready; a campaign whose text isn't ready is held back from sending until
// it is (see the next-campaigns query).
func (a *App) prepareAntiPromo(camp models.Campaign) (bool, error) {
	if !camp.AntiPromo {
		return true, nil
	}
	if camp.ContentType == models.CampaignContentTypePlain {
		return false, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("campaigns.antiPromoPlain"))
	}

	ap, err := a.getAntiPromo(camp.ID)
	if err != nil {
		return false, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}

	// A campaign that has started sending keeps the text it started with.
	if camp.StartedAt.Valid {
		return ap != nil && ap.HTML != "", nil
	}

	if ap != nil {
		switch ap.Status {
		case models.AntiPromoStatusPending, models.AntiPromoStatusRunning:
			return false, nil
		case models.AntiPromoStatusReady:
			if ap.HTML != "" && ap.SourceHash == antiPromoHash(camp) {
				return true, nil
			}
		}
	}

	// No text yet, the last generation failed, or the content changed since.
	if a.antiPromo.gen == nil {
		return false, echo.NewHTTPError(http.StatusBadRequest, a.i18n.T("campaigns.antiPromoNotConfigured"))
	}
	if err := a.queueAntiPromo(camp.ID); err != nil {
		return false, echo.NewHTTPError(http.StatusInternalServerError, err.Error())
	}
	return false, nil
}

// alertAntiPromoFailed tells the team when a scheduled campaign is held
// back because its anti-promo text could not be generated.
func (a *App) alertAntiPromoFailed(id int, genErr error) {
	camp, err := a.core.GetCampaign(id, "", "")
	if err != nil || camp.Status != models.CampaignStatusScheduled || !camp.AntiPromo {
		return
	}

	a.alerts.Send(fmt.Sprintf("Campaign %q (#%d) is on hold and won't send: its anti-promo text could not be generated.\n"+
		"Error: %s\n"+
		"Regenerate the text, or switch it off, on the campaign's Anti-promo tab: %s/admin/campaigns/%d#antipromo",
		camp.Name, camp.ID, genErr.Error(), strings.TrimRight(a.urlCfg.RootURL, "/"), camp.ID))
}
