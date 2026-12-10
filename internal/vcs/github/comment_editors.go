package github

import (
	"context"
	"log/slog"

	gh "github.com/google/go-github/v66/github"
)

// maxCommentEdits bounds the edit history read per comment. A longer history
// is not proven self-edited, so the comment is refused.
const maxCommentEdits = 100

// selfEditedComments returns the IDs of edited comments whose every edit was
// made by the comment's own author.
//
// GitHub lets anyone with write access edit another user's comment, and the
// REST payload does not name the editor. Without this check a PR author could
// edit a reviewer's old comment into `/reeve approve` and have it count as the
// reviewer's approval. GraphQL `userContentEdits` names every editor.
//
// It fails closed: an API error, a missing editor (deleted account) or an
// edit history longer than maxCommentEdits leaves the comment out, so the
// pr_comment source refuses it.
func (c *Client) selfEditedComments(ctx context.Context, comments []*gh.IssueComment) map[int64]bool {
	byNode := map[string]*gh.IssueComment{}
	var ids []string
	for _, cm := range comments {
		if !commentEdited(cm) || cm.GetNodeID() == "" {
			continue
		}
		byNode[cm.GetNodeID()] = cm
		ids = append(ids, cm.GetNodeID())
	}
	out := map[int64]bool{}
	if len(ids) == 0 {
		return out
	}
	const query = `query($ids:[ID!]!){nodes(ids:$ids){... on IssueComment{id author{login} userContentEdits(first:100){totalCount nodes{editor{login}}}}}}`
	body := map[string]any{"query": query, "variables": map[string]any{"ids": ids}}
	// The GraphQL endpoint sits beside the REST root: /graphql on
	// api.github.com and /api/graphql under GitHub Enterprise's /api/v3/.
	req, err := c.gh.NewRequest("POST", "../graphql", body)
	if err != nil {
		slog.Warn("comment edit history unavailable; edited approvals refused", "err", err)
		return out
	}
	var resp struct {
		Data struct {
			Nodes []struct {
				ID     string `json:"id"`
				Author *struct {
					Login string `json:"login"`
				} `json:"author"`
				UserContentEdits struct {
					TotalCount int `json:"totalCount"`
					Nodes      []struct {
						Editor *struct {
							Login string `json:"login"`
						} `json:"editor"`
					} `json:"nodes"`
				} `json:"userContentEdits"`
			} `json:"nodes"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if _, err := c.gh.Do(ctx, req, &resp); err != nil {
		slog.Warn("comment edit history unavailable; edited approvals refused", "err", err)
		return out
	}
	if len(resp.Errors) > 0 {
		slog.Warn("comment edit history unavailable; edited approvals refused", "err", resp.Errors[0].Message)
		return out
	}
	for _, n := range resp.Data.Nodes {
		cm, ok := byNode[n.ID]
		if !ok || n.Author == nil || n.Author.Login != cm.GetUser().GetLogin() {
			continue
		}
		edits := n.UserContentEdits
		if edits.TotalCount > maxCommentEdits || len(edits.Nodes) != edits.TotalCount {
			continue
		}
		self := true
		for _, e := range edits.Nodes {
			if e.Editor == nil || e.Editor.Login != n.Author.Login {
				self = false
				break
			}
		}
		if self {
			out[cm.GetID()] = true
		}
	}
	return out
}

// commentEdited reports whether GitHub moved updated_at after creation, its
// only REST signal that a comment was edited. Timestamps have one-second
// resolution, so an edit inside the creation second is not detected.
func commentEdited(cm *gh.IssueComment) bool {
	return !cm.GetUpdatedAt().IsZero() && !cm.GetUpdatedAt().Time.Equal(cm.GetCreatedAt().Time)
}
