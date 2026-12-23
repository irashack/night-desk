package api

import (
	"context"
	"net/http"
	"time"

	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/gnewsapi"
)

func (s *Server) postGNews(w http.ResponseWriter, r *http.Request) {
	result := s.runGNews(r)
	if result.Articles == nil {
		result.Articles = []gnewsapi.Article{}
	}
	jsonResponse(w, http.StatusOK, result)
}

func (s *Server) runGNews(r *http.Request) gnewsapi.Result {
	scope := current(r).scope
	cfg := s.Config()
	key := cfg.Server.GNewsAPI.Key()
	p, ok := cfg.Paper(scope.PaperID())
	if !ok || key == "" {
		return gnewsapi.Result{Status: gnewsapi.NotDue}
	}
	searches := p.ActiveGNews()
	if len(searches) == 0 {
		return gnewsapi.Result{Status: gnewsapi.NotDue}
	}
	if r.ContentLength != 0 || r.URL.RawQuery != "" {
		return gnewsapi.Result{Status: gnewsapi.Rejected}
	}
	total := 0
	for _, paper := range cfg.Papers {
		total += len(paper.GNewsAPI)
	}
	locale, _ := p.NewsLocale()
	lang := gnewsapi.Language(locale)
	ids := make([]string, 0, len(searches))
	byID := make(map[string]config.GNewsSearch, len(searches))
	for _, q := range searches {
		id := gnewsapi.ID(p.ID, q.Section, q.Query, lang)
		ids = append(ids, id)
		byID[id] = q
	}

	ctx, cancel := context.WithTimeout(r.Context(), gnewsapi.Timeout)
	defer cancel()
	start := s.now()
	result, err := s.Store.ReserveGNews(ctx, scope, ids, total, start)
	if err != nil || ctx.Err() != nil {
		return gnewsapi.Result{Status: gnewsapi.Unavailable}
	}
	if result.Status != gnewsapi.OK {
		return result
	}
	q := byID[result.Search]
	articles, status := s.GNews.Search(ctx, key, q.Query, lang, start)
	// Record provider limits even if the worker disconnected.
	finish, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer stop()
	retry, err := s.Store.FinishGNews(finish, start, s.now(), status)
	if err != nil {
		return gnewsapi.Result{Status: gnewsapi.Unavailable}
	}
	if status != gnewsapi.OK {
		return gnewsapi.Result{Status: status, RetryAt: retry}
	}
	result.Articles, result.Section = articles, q.Section
	return result
}
