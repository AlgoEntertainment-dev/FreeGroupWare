package server

import (
	"context"
	"errors"
	"net/http"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/search"
)

// ---------------------------------------------------------------------------
// 横断検索
//
//   - 検索語は POST の本文で受け取る（URL・アクセスの記録に残さない）。検索語は操作履歴にもログにも書かない
//   - 経路はログインしていればだれでも使える。種類ごとの見る権限（その種類の一覧と同じ決まり）は、検索の中で業務の DB で確かめる
//   - 索引の中身を直接返す API は作らない。結果は、見てよいと確かめた記録を、業務の DB のいまの内容から作る
// ---------------------------------------------------------------------------

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) error {
	var req search.Request
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	res, err := s.search.Search(r.Context(), principalFrom(r.Context()), req)
	if err != nil {
		return searchError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

// handleSearchMeta は、見る人が探せる種類（絞り込みの選択肢）と索引の状況を返す。
func (s *Server) handleSearchMeta(w http.ResponseWriter, r *http.Request) error {
	m, err := s.search.Meta(r.Context(), principalFrom(r.Context()))
	if err != nil {
		return searchError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, m)
	return nil
}

// handleSearchStatus は、索引の状況（件数・反映待ち・作り直しの進み具合）を返す（search.index:manage）。
func (s *Server) handleSearchStatus(w http.ResponseWriter, r *http.Request) error {
	st, err := s.search.Status(r.Context())
	if err != nil {
		return searchError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, st)
	return nil
}

// handleSearchReindex は、索引をすべて作り直す（search.index:manage）。新しいファイルに作って確かめてから切り替えるので、
// 作り直しのあいだも、いまの索引で検索できる。
func (s *Server) handleSearchReindex(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	started, err := s.search.Reindex(ctx)
	if err != nil {
		return searchError(err)
	}
	msg := "検索の索引を新しいファイルに作り直しています。終わるまでは、いまの索引で探せます。"
	if started {
		e := auditEntryBase(r)
		e.Action = audit.ActionSearchReindex
		e.TargetType = "search_index"
		e.Summary = "検索の索引の作り直しを始めました"
		audit.Record(ctx, s.db.Write(), e)
	} else {
		msg = "いま作り直しています。終わるまでお待ちください。"
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"started": started, "message": msg})
	return nil
}

// searchError は、検索の誤りを応答にする（検索語は入れない）。
func searchError(err error) error {
	var in *search.InputError
	switch {
	case errors.As(err, &in):
		e := httpx.BadRequest(in.Message, in.Remedy)
		e.Code = "search_input"
		if in.Field != "" {
			e.WithField(in.Field, in.Message)
		}
		return e
	case errors.Is(err, search.ErrDeletedNotAllowed):
		return httpx.Forbidden("「削除済みを含む」で探すには、削除済みのもの（ごみ箱）を見る権限が要ります。管理者にお問い合わせください。")
	case errors.Is(err, search.ErrBusy), errors.Is(err, context.DeadlineExceeded):
		// 同時に動かせる検索の数を超えた（待っても時間切れになる見込み・待ち時間＋処理時間の上限を過ぎた）。
		// 長く待たせるより、分かる文で断る
		return &httpx.APIError{
			Status: http.StatusServiceUnavailable, Code: "search_busy",
			Message: "いま検索が混み合っています。少し待ってから、もう一度お試しください。",
			Remedy:  "言葉を増やして探す範囲を狭めるか、種類をしぼると軽くなります。急ぐときは、それぞれの画面の一覧の検索をお使いください。",
		}
	case errors.Is(err, search.ErrUnavailable), errors.Is(err, search.ErrClosed):
		return &httpx.APIError{
			Status: http.StatusServiceUnavailable, Code: "search_unavailable",
			Message: "いまは横断検索を使えません。",
			Remedy:  "それぞれの画面の一覧の検索をお使いください。管理者は「検索の索引」の画面で状況を確かめてください。",
		}
	}
	return err
}

// Search は横断検索の窓口を返す（試験と起動の組み立てで使う）。
func (s *Server) Search() *search.Service { return s.search }

// Close は、このサーバーが作った横断検索の索引を閉じる（起動の組み立てが渡したものは、渡した側で閉じる）。
// 断った要求の数のうち、まだログに書いていないものは、ここで書く（refusals.go）。
func (s *Server) Close() error {
	s.refusals.stop()
	if s.ownsSearch && s.search != nil {
		return s.search.Close()
	}
	return nil
}
