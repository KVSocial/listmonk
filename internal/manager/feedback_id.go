package manager

import (
	"net/textproto"
	"strconv"
	"strings"
)

const (
	// feedbackIDHeader is read by Gmail's spam feedback loop, which reports
	// spam rates per identifier in Google Postmaster Tools.
	feedbackIDHeader = "Feedback-ID"

	// feedbackIDSender is the mandatory last field (SenderId) of Feedback-ID.
	// Gmail requires it to be 5-15 characters and the same on every message.
	feedbackIDSender = "kvsocial"
)

// addFeedbackID sets "Feedback-ID: c<campaign ID>:kvsocial" so that Postmaster
// can report Gmail spam complaints per campaign. A non-empty tag adds a field,
// as in "c<campaign ID>:<tag>:kvsocial", such as the half of an A/B test the
// message belongs to. A Feedback-ID already set by
// the campaign's own headers (in any letter case) is kept, so a message never
// carries two of them. An empty one, such as a header template that rendered
// blank, is replaced.
func addFeedbackID(h textproto.MIMEHeader, campID int, tag string) {
	if campID <= 0 || strings.TrimSpace(h.Get(feedbackIDHeader)) != "" {
		return
	}
	v := "c" + strconv.Itoa(campID) + ":"
	if tag != "" {
		v += tag + ":"
	}
	h.Set(feedbackIDHeader, v+feedbackIDSender)
}
