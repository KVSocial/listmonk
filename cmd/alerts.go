package main

import (
	"log"
	"os"

	"github.com/knadh/koanf/v2"
	"github.com/knadh/listmonk/internal/alerts"
)

// initAlerts sets up team alerts, such as a campaign held back because its
// anti-promo text failed. They go to a Pumble channel through an incoming
// webhook, set with LISTMONK_alerts__pumble_webhook_url or, as in the team's
// other apps, PUMBLE_LOGS_WEBHOOK_URL. Without one, alerts are only logged.
func initAlerts(ko *koanf.Koanf) alerts.Alerter {
	lo := log.New(os.Stdout, "alerts: ", log.Ldate|log.Ltime|log.Lshortfile)

	url := ko.String("alerts.pumble_webhook_url")
	if url == "" {
		url = os.Getenv("PUMBLE_LOGS_WEBHOOK_URL")
	}
	if url == "" {
		lo.Println("no Pumble webhook set (PUMBLE_LOGS_WEBHOOK_URL); alerts are only logged")
		return alerts.Log{L: lo}
	}

	prefix := ko.String("alerts.prefix")
	if prefix == "" {
		prefix = "[listmonk]"
	}
	return alerts.NewPumble(url, prefix, lo)
}
