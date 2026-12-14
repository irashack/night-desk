package reader

import (
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/irashack/night-desk/internal/store"
)

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	v := s.base(r)
	v.Query = r.URL.Query().Get("q")
	saved := r.URL.Query().Get("saved")
	if saved != "" && saved != "1" {
		http.Error(w, "saved: must be 1 or omitted", http.StatusBadRequest)
		return
	}
	v.SavedOnly = saved == "1"
	in, ok := store.ParseSearchIn(r.URL.Query().Get("in"))
	if !ok {
		http.Error(w, "in: must be writer, stance, outlets or omitted", http.StatusBadRequest)
		return
	}
	v.SearchIn = string(in)
	if utf8.RuneCountInString(v.Query) > 500 {
		http.Error(w, "q: must be at most 500 characters", http.StatusBadRequest)
		return
	}
	page := 1
	if q := r.URL.Query().Get("page"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > 1000000 {
			http.Error(w, "page: must be a whole number from 1", http.StatusBadRequest)
			return
		}
		page = n
	}
	// One extra result says whether there is a next page.
	results, err := s.Store.SearchPage(r.Context(), current(r).scope, v.Query, in, v.SavedOnly, (page-1)*store.SearchPageSize, store.SearchPageSize+1)
	if err != nil {
		http.Error(w, "Search unavailable", http.StatusInternalServerError)
		return
	}
	v.Results = results
	if page > 1 {
		v.Previous = page - 1
	}
	if len(results) > store.SearchPageSize {
		v.Results = results[:store.SearchPageSize]
		v.Next = page + 1
	}
	s.render(w, "search", v)
}
