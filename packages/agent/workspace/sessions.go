package workspace

import (
	"time"

	"terva.sh/terva/packages/agent/ctrlproto"
	"terva.sh/terva/packages/session"
)

// Wire-to-core session mapping. It reads ctrlproto.SessionInfo, which this
// package owns, so it belongs here rather than in the composition root that
// happened to need it first.

// SessionSummariesFromInfos maps the session group's wire view back onto the
// picker's native row type. FirstUserText stays empty deliberately: the
// service already folds it into Title (titleFromFirstText), which is the only
// thing the picker uses it for.
func SessionSummariesFromInfos(infos []ctrlproto.SessionInfo) []session.SessionSummary {
	out := make([]session.SessionSummary, 0, len(infos))
	for _, in := range infos {
		started, _ := time.Parse(time.RFC3339, in.Created)
		out = append(out, session.SessionSummary{
			Path:         in.Path,
			Started:      started,
			Model:        in.Model,
			Provider:     in.Provider,
			MessageCount: in.Messages,
			TotalCost:    in.Usage.CostUSD,
			Title:        in.Title,
			Live:         in.Live,
			Busy:         in.Busy,
			Waiting:      in.Waiting,
		})
	}
	return out
}

// ArchivedSessionsFromInfos maps the archive group's wire view back onto the
// session picker's native archived row type so local and attach modes share
// the exact same wire-backed listing.
func ArchivedSessionsFromInfos(infos []ctrlproto.ArchivedSessionInfo) []session.ArchivedSession {
	out := make([]session.ArchivedSession, 0, len(infos))
	for _, in := range infos {
		started, _ := time.Parse(time.RFC3339, in.Started)
		archivedAt, _ := time.Parse(time.RFC3339, in.ArchivedAt)
		out = append(out, session.ArchivedSession{
			SessionSummary: session.SessionSummary{
				Started:       started,
				Model:         in.Model,
				Provider:      in.Provider,
				MessageCount:  in.MessageCount,
				TotalCost:     in.TotalCost,
				Title:         in.Title,
				FirstUserText: in.Preview,
			},
			ID:         in.ID,
			ArchivedAt: archivedAt,
			Bytes:      in.Bytes,
			Original:   in.Original,
		})
	}
	return out
}
