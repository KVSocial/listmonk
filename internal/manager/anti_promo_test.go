package manager

import (
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/knadh/listmonk/models"
)

// The campaign manager adds the hidden anti-promo text to HTML campaign
// messages, to half the subscribers in an A/B test, and tags the Feedback-ID
// with the half each message is in.
func TestAntiPromoMessages(t *testing.T) {
	const hidden = "<p>hidden essay</p>"

	for _, tc := range []struct {
		name        string
		on, ab      bool
		html        string
		contentType string
		subID       int
		wantText    bool
		wantFBID    string
	}{
		{name: "off", subID: 2, html: hidden, wantFBID: "c42:kvsocial"},
		{name: "on", on: true, subID: 2, html: hidden, wantText: true, wantFBID: "c42:kvsocial"},
		{name: "on without generated text", on: true, subID: 2, wantFBID: "c42:kvsocial"},
		{name: "plain text campaign", on: true, subID: 2, html: hidden, contentType: models.CampaignContentTypePlain, wantFBID: "c42:kvsocial"},
		// (42 + 2) is even: this subscriber gets the text.
		{name: "A/B half with text", on: true, ab: true, subID: 2, html: hidden, wantText: true, wantFBID: "c42:ap1:kvsocial"},
		// (42 + 3) is odd: this one does not.
		{name: "A/B half without text", on: true, ab: true, subID: 3, html: hidden, wantFBID: "c42:ap0:kvsocial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(Config{Concurrency: 1, MessageRate: 10}, &dailyLimitTestStore{}, nil, log.New(io.Discard, "", 0))
			sender := &headerCaptureMessenger{got: make(chan models.Message, 1)}
			if err := m.AddMessenger(sender); err != nil {
				t.Fatal(err)
			}
			go m.Run()
			defer m.Close()

			ct := tc.contentType
			if ct == "" {
				ct = models.CampaignContentTypeHTML
			}
			camp := &models.Campaign{
				Messenger:     sender.Name(),
				Body:          "<p>visible</p>",
				ContentType:   ct,
				AntiPromo:     tc.on,
				AntiPromoAB:   tc.ab,
				AntiPromoHTML: tc.html,
				TemplateBody:  `<html><body>{{ template "content" . }}</body></html>`,
			}
			camp.ID = 42
			if err := camp.CompileTemplate(m.TemplateFuncs(camp)); err != nil {
				t.Fatal(err)
			}
			sub := models.Subscriber{Email: "test@example.com"}
			sub.ID = tc.subID
			msg, err := m.NewCampaignMessage(camp, sub)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.PushCampaignMessage(msg); err != nil {
				t.Fatal(err)
			}

			select {
			case out := <-sender.got:
				body := string(out.Body)
				if got := strings.Contains(body, hidden); got != tc.wantText {
					t.Errorf("body has the text = %v, want %v: %s", got, tc.wantText, body)
				}
				if tc.wantText && !strings.Contains(body, "display:none") {
					t.Errorf("the text is not hidden: %s", body)
				}
				if tc.wantText && !strings.HasSuffix(strings.TrimSpace(body), "</div>\n</body></html>") {
					t.Errorf("the text is not just before </body>: %s", body)
				}
				if got := out.Headers.Get("Feedback-ID"); got != tc.wantFBID {
					t.Errorf("Feedback-ID = %q, want %q", got, tc.wantFBID)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("message was not sent")
			}
		})
	}
}
