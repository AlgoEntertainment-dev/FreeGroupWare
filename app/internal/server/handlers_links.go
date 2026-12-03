package server

import (
	"errors"
	"net/http"
	"strings"

	"gyomu/app/internal/httpx"
	"gyomu/app/internal/links"
	"gyomu/app/internal/trash"
)

// 「資料・リンク」のリンク集の API。
// 見られるのは、全社向けか対象部署に入っている人だけ（見られないリンクは一覧にも出さず、個別の操作は 404）。
// リンク先のログイン情報は受け取らない・保存しない。

func (s *Server) linkAccess(r *http.Request) (links.Access, error) {
	return links.ResolveAccess(r.Context(), s.db.Read(), principalFrom(r.Context()))
}

// linkError は、URL について確かめてほしいことがあるとき（まだ保存していない）を、画面に出せる応答にする。
func linkError(err error) error {
	var we *links.WarningError
	if errors.As(err, &we) {
		msg := strings.Join(we.Warnings, " ")
		e := httpx.UnprocessableEntity(msg)
		e.Code = "link_url_warning"
		e.Remedy = "内容を確かめたうえで保存するときは、「確かめたうえで保存する」を押してください。"
		return e.WithField("url", msg)
	}
	return err
}

func (s *Server) handleListLinks(w http.ResponseWriter, r *http.Request) error {
	a, err := s.linkAccess(r)
	if err != nil {
		return err
	}
	list, err := s.links.List(r.Context(), a)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "total": len(list), "can_manage": a.CanManage})
	return nil
}

// handleLinksMeta は、リンクの画面に要るもの（分類・部署・選べる部署・できる操作）を返す。
func (s *Server) handleLinksMeta(w http.ResponseWriter, r *http.Request) error {
	a, err := s.linkAccess(r)
	if err != nil {
		return err
	}
	cats, err := s.links.Categories(r.Context())
	if err != nil {
		return err
	}
	depts, err := s.departmentRefs(r)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"categories": cats, "departments": depts, "selectable_department_ids": selectable(a.ManageAll, a.Own, depts),
		"can": map[string]bool{"manage": a.CanManage, "manage_all": a.ManageAll, "target_all": a.ManageAll},
	})
	return nil
}

func (s *Server) handleCreateLink(w http.ResponseWriter, r *http.Request) error {
	var req links.Input
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.linkAccess(r)
	if err != nil {
		return err
	}
	id, err := s.links.Create(r.Context(), a, bizActor(r), req)
	if err != nil {
		return linkError(err)
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id})
	return nil
}

func (s *Server) handleUpdateLink(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req links.Input
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.linkAccess(r)
	if err != nil {
		return err
	}
	if err := s.links.Update(r.Context(), a, bizActor(r), id, req); err != nil {
		return linkError(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleDeleteLink(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindLink, id)
}

func (s *Server) handleCreateLinkCategory(w http.ResponseWriter, r *http.Request) error {
	var req categoryReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.linkAccess(r)
	if err != nil {
		return err
	}
	id, err := s.links.SaveCategory(r.Context(), a, bizActor(r), 0, req.Name, req.SortOrder, 0)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id})
	return nil
}

func (s *Server) handleUpdateLinkCategory(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req categoryReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.linkAccess(r)
	if err != nil {
		return err
	}
	if _, err := s.links.SaveCategory(r.Context(), a, bizActor(r), id, req.Name, req.SortOrder, req.Version); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleDeleteLinkCategory(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindLinkCategory, id)
}
