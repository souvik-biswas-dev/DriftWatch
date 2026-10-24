package api

import (
	"log/slog"

	"github.com/gin-gonic/gin"
)

// userToken loads and decrypts the user's stored GitHub OAuth token, writing
// the error response itself when it isn't usable.
func (s *Server) userToken(c *gin.Context) (string, bool) {
	enc, err := s.Store.UserGithubToken(c.Request.Context(), userID(c))
	if err != nil || enc == "" {
		fail(c, 400, "no GitHub token — log in with GitHub first", "NO_GITHUB_TOKEN")
		return "", false
	}
	tok, err := s.Box.Decrypt(enc)
	if err != nil {
		slog.Error("decrypt user github token", "error", err)
		fail(c, 500, "could not read GitHub token", "DECRYPT_ERROR")
		return "", false
	}
	return tok, true
}

// githubRepos powers the repo picker (private repos included, via the user's
// own OAuth token).
func (s *Server) githubRepos(c *gin.Context) {
	tok, found := s.userToken(c)
	if !found {
		return
	}
	repos, err := s.GH.ListUserRepos(c.Request.Context(), tok)
	if err != nil {
		slog.Warn("list github repos", "error", err)
		fail(c, 502, "could not list GitHub repos", "GITHUB_ERROR")
		return
	}
	ok(c, 200, repos, "")
}

func (s *Server) githubBranches(c *gin.Context) {
	owner, repo := c.Param("owner"), c.Param("repo")
	if !repoPart.MatchString(owner) || !repoPart.MatchString(repo) {
		fail(c, 400, "invalid repository", "INVALID_REPO")
		return
	}
	tok, found := s.userToken(c)
	if !found {
		return
	}
	br, err := s.GH.ListBranches(c.Request.Context(), owner, repo, tok)
	if err != nil {
		slog.Warn("list github branches", "error", err)
		fail(c, 502, "could not list branches", "GITHUB_ERROR")
		return
	}
	ok(c, 200, br, "")
}
