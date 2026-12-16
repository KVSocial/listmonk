package manager

import (
	"io"
	"log"
	"net/textproto"
	"testing"
	"time"

	"github.com/knadh/listmonk/models"
)

func TestAddFeedbackID(t *testing.T) {
	tests := []struct {
		name   string
		campID int
		tag    string
		custom map[string]string
		want   []string
	}{
		{name: "adds campaign label", campID: 183, want: []string{"c183:kvsocial"}},
		{name: "keeps campaign header", campID: 183, custom: map[string]string{"Feedback-ID": "c183:webinar:kvsocial"}, want: []string{"c183:webinar:kvsocial"}},
		{name: "keeps campaign header in any case", campID: 183, custom: map[string]string{"feedback-id": "series:kvsocial"}, want: []string{"series:kvsocial"}},
		{name: "replaces an empty campaign header", campID: 183, custom: map[string]string{"Feedback-ID": " "}, want: []string{"c183:kvsocial"}},
		{name: "skips messages without a campaign", campID: 0, want: nil},
		{name: "adds an A/B tag", campID: 183, tag: "ap1", want: []string{"c183:ap1:kvsocial"}},
		{name: "keeps campaign header over a tag", campID: 183, tag: "ap0", custom: map[string]string{"Feedback-ID": "x:kvsocial"}, want: []string{"x:kvsocial"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Build headers the way the worker does for a campaign's custom headers.
			h := textproto.MIMEHeader{}
			for k, v := range tc.custom {
				h.Add(k, v)
			}

			addFeedbackID(h, tc.campID, tc.tag)

			got := h.Values("Feedback-ID")
			if len(got) != len(tc.want) {
				t.Fatalf("Feedback-ID = %q, want %q", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("Feedback-ID = %q, want %q", got, tc.want)
				}
			}
		})
	}
}

type headerCaptureMessenger struct {
	Messenger
	got chan models.Message
}

func (*headerCaptureMessenger) Name() string { return "capture" }
func (m *headerCaptureMessenger) Push(msg models.Message) error {
	m.got <- msg
	return nil
}

// A campaign message pushed the way "Send test" does reaches the messenger
// with exactly one Feedback-ID, alongside the campaign's other headers.
func TestCampaignMessageCarriesFeedbackID(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers models.Headers
		want    string
	}{
		{name: "automatic", headers: models.Headers{{"X-Custom": "kept"}}, want: "c42:kvsocial"},
		{name: "campaign override", headers: models.Headers{{"X-Custom": "kept"}, {"Feedback-ID": "c{{ .Campaign.ID }}:webinar:kvsocial"}}, want: "c42:webinar:kvsocial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(Config{Concurrency: 1, MessageRate: 10}, &dailyLimitTestStore{}, nil, log.New(io.Discard, "", 0))
			sender := &headerCaptureMessenger{got: make(chan models.Message, 1)}
			if err := m.AddMessenger(sender); err != nil {
				t.Fatal(err)
			}
			go m.Run()
			defer m.Close()

			camp := &models.Campaign{Messenger: sender.Name(), Body: "test", Headers: tc.headers}
			camp.ID = 42
			if err := camp.CompileTemplate(m.TemplateFuncs(camp)); err != nil {
				t.Fatal(err)
			}
			sub := models.Subscriber{Email: "test@example.com"}
			sub.ID = 1
			msg, err := m.NewCampaignMessage(camp, sub)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.PushCampaignMessage(msg); err != nil {
				t.Fatal(err)
			}

			select {
			case out := <-sender.got:
				if got := out.Headers.Values("Feedback-ID"); len(got) != 1 || got[0] != tc.want {
					t.Fatalf("Feedback-ID = %q, want [%q]", got, tc.want)
				}
				if got := out.Headers.Get("X-Custom"); got != "kept" {
					t.Fatalf("X-Custom = %q, want kept", got)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("message was not sent")
			}
		})
	}
}
