package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/audit"
	"gyomu/app/internal/documents"
	"gyomu/app/internal/filescan"
	"gyomu/app/internal/filestore"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/trash"
)

// 「資料・リンク」の共有資料の API。
// 見られる資料は documents.Access（対象部署・部署のフォルダ・閲覧の範囲）で決め、見られない資料は 404（有るかどうかも見せない）。
// ファイルは 1 つずつ受け取りながら確かめ（上限・空き容量・中身の形式）、DB に登録できたものだけを残す。

func (s *Server) documentAccess(r *http.Request) (documents.Access, error) {
	return documents.ResolveAccess(r.Context(), s.db.Read(), principalFrom(r.Context()))
}

// departmentRef は、部署の名前（部署名は全員に見せる）。
type departmentRef struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	ParentID *int64 `json:"parent_id"`
}

func (s *Server) departmentRefs(r *http.Request) ([]departmentRef, error) {
	rows, err := s.db.Read().QueryContext(r.Context(), `SELECT id, name, parent_id FROM department WHERE deleted_at IS NULL ORDER BY sort_order, name, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := []departmentRef{}
	for rows.Next() {
		var d departmentRef
		var parent *int64
		if err := rows.Scan(&d.ID, &d.Name, &parent); err != nil {
			return nil, err
		}
		d.ParentID = parent
		list = append(list, d)
	}
	return list, rows.Err()
}

func selectable(all bool, own []int64, depts []departmentRef) []int64 {
	out := []int64{}
	if all {
		for _, d := range depts {
			out = append(out, d.ID)
		}
		return out
	}
	return append(out, own...)
}

// handleDocumentsMeta は、共有資料の画面に要るもの（形式・上限・資料の種類・見られるフォルダ・部署・できる操作）を返す。
func (s *Server) handleDocumentsMeta(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	tree, err := s.documents.Folders(ctx, a)
	if err != nil {
		return err
	}
	cats, err := s.documents.Categories(ctx)
	if err != nil {
		return err
	}
	depts, err := s.departmentRefs(r)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"formats": documents.Formats, "allowed_text": documents.AllowedText, "max_bytes": s.documents.Files().MaxBytes(),
		"categories": cats, "folders": tree.Folders, "root_count": tree.RootCount,
		"departments": depts, "selectable_department_ids": selectable(a.All, a.Own, depts),
		"can": map[string]bool{
			"create": a.CanCreate, "update": a.CanUpdate, "replace": a.CanReplace, "folder": a.CanFolder,
			"delete": a.CanDelete, "restore": a.CanRestore, "manage_all": a.ManageAll, "target_all": a.All,
			"categories": a.CanFolder && a.All,
		},
	})
	return nil
}

func (s *Server) handleListDocuments(w http.ResponseWriter, r *http.Request) error {
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	qv := r.URL.Query()
	f := documents.ListFilter{
		Q: qv.Get("q"), FolderID: int64(queryInt(r, "folder_id", 0)), Root: qv.Get("root") == "1",
		CategoryID: int64(queryInt(r, "category_id", 0)), DepartmentID: int64(queryInt(r, "department_id", 0)),
		Tag: qv.Get("tag"), Page: queryInt(r, "page", 1), PerPage: queryInt(r, "per_page", 50),
	}
	list, total, err := s.documents.List(r.Context(), a, f)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "total": total, "page": f.Page, "per_page": f.PerPage})
	return nil
}

func (s *Server) handleGetDocument(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	d, err := s.documents.Get(r.Context(), a, id)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, d)
	return nil
}

// documentFileError は、ファイルの受け取りの失敗を、画面に出せる応答にする。
// 名前・大きさ・形式の理由はだれにでも見せる。ウイルスの検査で受け付けなかった理由は、管理者にだけ見せる（fileIntakeError）。
func documentFileError(r *http.Request, err error, name string) error {
	label := documents.CleanFileName(name)
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe):
		e := httpx.UnprocessableEntity("送られてきたファイルが大きすぎます。")
		e.Code = "document_file_rejected"
		return e.WithField("files", "ファイルを小さくするか、分けて登録してください。")
	case filescan.IsRejection(err):
		e := httpx.UnprocessableEntity(fmt.Sprintf("「%s」を登録できません。%s", label, err.Error()))
		e.Code = "document_file_rejected"
		return e.WithField("files", err.Error())
	}
	if e := fileIntakeError(r, err, name, "files"); e != nil {
		return e
	}
	return err
}

// readUpload は、multipart の送信から「meta」（JSON）とファイルを 1 つずつ読み、ファイルは受け取りの共通の口（filescan）で
// 隔離の場所に置いて確かめ（名前・大きさ・形式・ウイルスの検査）、安全なものだけを置く。
// 途中で失敗したら、置いたファイルを片付けてエラーを返す。maxFiles を超えるファイルは断る。channel は記録に残す経路。
func (s *Server) readUpload(w http.ResponseWriter, r *http.Request, meta any, maxFiles int, channel string) ([]documents.Stored, error) {
	files := s.documents.Files()
	r.Body = http.MaxBytesReader(w, r.Body, files.MaxBytes()*int64(maxFiles)+(1<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, httpx.BadRequest("ファイルを受け取れませんでした（送り方が正しくありません）。", "画面から操作し直してください。")
	}
	// 空き容量は、送信の全体の大きさで先に確かめる。1 つずつの大きさは、受け取りながら上限で確かめる
	// （全体の大きさを 1 つのファイルの大きさとして確かめると、合わせて上限を超える一括の登録を 1 つ目から断ってしまうため）
	if err := files.CheckSpace(r.ContentLength); err != nil {
		return nil, documentFileError(r, err, "")
	}
	var stored []documents.Stored
	fail := func(err error) ([]documents.Stored, error) {
		for _, st := range stored {
			files.DiscardStored(st)
		}
		return nil, err
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				return fail(documentFileError(r, err, ""))
			}
			return fail(documentFileError(r, documents.ErrInterrupted, ""))
		}
		switch part.FormName() {
		case "meta":
			err := json.NewDecoder(io.LimitReader(part, 64<<10)).Decode(meta)
			_ = part.Close()
			if err != nil {
				return fail(httpx.BadRequest("資料の情報を読めませんでした。", "画面から操作し直してください。"))
			}
		case "files", "file":
			name := part.FileName()
			if name == "" {
				_ = part.Close()
				continue
			}
			if len(stored) >= maxFiles {
				_ = part.Close()
				return fail(httpx.UnprocessableEntity(fmt.Sprintf("一度に登録できるのは %d ファイルまでです。", maxFiles)).WithField("files", "分けて登録してください。"))
			}
			// 1 つのファイルの大きさは分からない（送信の全体の大きさは、ほかのファイルも含むため使わない）
			st, err := files.Put(r.Context(), documents.Upload{Name: name, Body: part, Channel: channel, Actor: fileActor(r)})
			_ = part.Close()
			if err != nil {
				return fail(documentFileError(r, err, name))
			}
			stored = append(stored, st)
		default:
			_ = part.Close()
		}
	}
	return stored, nil
}

type documentCreateReq struct {
	documents.Meta
	RequestKey string `json:"request_key"`
}

// handleCreateDocuments は、1 つ以上のファイルを、それぞれ新しい資料（第 1 版）として登録する（すべてか、1 つも登録しない）。
func (s *Server) handleCreateDocuments(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	var req documentCreateReq
	stored, err := s.readUpload(w, r, &req, 20, filescan.ChannelDocument)
	if err != nil {
		return err
	}
	ids, _, err := s.documents.Create(ctx, a, bizActor(r), documents.CreateInput{Meta: req.Meta, RequestKey: req.RequestKey}, stored)
	if err != nil {
		// 登録のときに、ほかの登録と合わせて容量の上限を超えた（置いたファイルは片付けてある）
		if e := fileStorageError(r, err); e != nil {
			return e
		}
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, createdBody(ctx, map[string]any{"id": ids[0], "ids": ids}))
	return nil
}

func (s *Server) handleUpdateDocument(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req documents.UpdateInput
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	if err := s.documents.Update(r.Context(), a, bizActor(r), id, req); err != nil {
		return err
	}
	d, err := s.documents.Get(r.Context(), a, id)
	if err != nil {
		// 変えたあと、対象部署から自分を外したなど、もう見られなくなったとき
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "visible": false})
		return nil
	}
	httpx.WriteJSON(w, http.StatusOK, d)
	return nil
}

func queryVersion(r *http.Request) (int, error) {
	v, err := strconv.Atoi(r.URL.Query().Get("version"))
	if err != nil || v <= 0 {
		return 0, httpx.BadRequest("版が指定されていません。", "画面を読み込み直してから、もう一度操作してください。")
	}
	return v, nil
}

// handleDeleteDocument は資料を削除する（ごみ箱へ。?version の版で。ファイルと過去の版は、完全に削除するまで残す）。
func (s *Server) handleDeleteDocument(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindDocument, id)
}

type documentVersionReq struct {
	// BaseVersion は、画面が読んだときのいまの版（ほかの人が先に差し替えていたら上書きしない）
	BaseVersion int    `json:"base_version"`
	Note        string `json:"note"`
}

// handleAddDocumentVersion は、ダウンロードして編集したファイルを、新しい版として登録する（前の版は残る）。
func (s *Server) handleAddDocumentVersion(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	// 見られない資料には、ファイルを受け取る前に断る（中身を置かない）
	if _, err := s.documents.Get(r.Context(), a, id); err != nil {
		return err
	}
	var req documentVersionReq
	stored, err := s.readUpload(w, r, &req, 1, filescan.ChannelDocumentVersion)
	if err != nil {
		return err
	}
	if len(stored) != 1 {
		return httpx.UnprocessableEntity("新しい版のファイルを 1 つ選んでください。").WithField("files", "ファイルを選んでください。")
	}
	no, err := s.documents.AddVersion(r.Context(), a, bizActor(r), id, req.BaseVersion, req.Note, stored[0])
	if err != nil {
		if e := fileStorageError(r, err); e != nil {
			return e
		}
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "version_no": no})
	return nil
}

func (s *Server) handleRestoreDocumentVersion(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	no, err := pathVersionNo(r)
	if err != nil {
		return err
	}
	var req documentVersionReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	newNo, err := s.documents.RestoreVersion(r.Context(), a, bizActor(r), id, no, req.BaseVersion, req.Note)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "version_no": newNo})
	return nil
}

func pathVersionNo(r *http.Request) (int, error) {
	no, err := strconv.Atoi(r.PathValue("no"))
	if err != nil || no <= 0 {
		return 0, httpx.BadRequest("版の番号が正しくありません。", "一覧から選び直してください。")
	}
	return no, nil
}

func (s *Server) handleDownloadDocumentVersion(w http.ResponseWriter, r *http.Request) error {
	return s.serveDocumentVersion(w, r, false)
}

func (s *Server) handlePreviewDocumentVersion(w http.ResponseWriter, r *http.Request) error {
	return s.serveDocumentVersion(w, r, true)
}

// serveDocumentVersion は版のファイルを返す。ダウンロードは必ず添付として返し、プレビューは PDF・画像だけを画面の中で見せる
// （HTML・SVG などは登録できないため、ここに来ない）。ダウンロードは操作履歴に残す。
func (s *Server) serveDocumentVersion(w http.ResponseWriter, r *http.Request, inline bool) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	no, err := pathVersionNo(r)
	if err != nil {
		return err
	}
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	d, v, err := s.documents.VersionFile(r.Context(), a, id, no)
	if err != nil {
		return err
	}
	if inline && !v.Preview {
		return httpx.BadRequest("この形式は、ブラウザの中では見られません。", "ダウンロードして開いてください。")
	}
	// 大きなファイルを遅い回線（VPN など）で取り出しても、途中で切らない（longresponse.go）
	allowLongResponse(w, fileDownloadWriteLimit)
	// 見出し: Content-Type（確かめた形式）・nosniff・no-store・Content-Disposition。Range に応える。いつもアプリが中継する
	// （署名つきの URL へは移さない）
	opts := filestore.ServeOptions{ContentType: v.ContentType(), Disposition: contentDisposition(v.OriginalName), Size: v.SizeBytes}
	if inline {
		// 画面の中で見せるときは、CSP を付ける
		opts.Disposition = inlineDisposition(v.OriginalName)
		if v.Format == "pdf" {
			// ブラウザの PDF の表示の部品を動かすため object-src だけを許す（ほかのページに埋め込ませない）
			opts.CSP = "object-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
		} else {
			opts.CSP = "default-src 'none'; img-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; sandbox"
		}
	}
	// 置き場の記録が、いまの会社のものかを確かめてから渡す
	if err := s.documents.Files().Serve(w, r, v.StoredName(), opts); err != nil {
		if errors.Is(err, filestore.ErrNotFound) {
			return httpx.NotFound("資料のファイル")
		}
		return fileStorageReadError(err)
	}

	if !inline {
		e := auditEntryBase(r)
		e.Action = audit.ActionExport
		e.TargetType = "document"
		e.TargetID = &d.ID
		e.Summary = fmt.Sprintf("共有資料「%s」（第 %d 版）をダウンロードしました", d.Title, v.No)
		audit.Record(r.Context(), s.db.Write(), e)
	}
	return nil
}

// inlineDisposition は、画面の中で見せるときの Content-Disposition（名前は contentDisposition と同じ形）。
func inlineDisposition(name string) string {
	return "inline" + strings.TrimPrefix(contentDisposition(name), "attachment")
}

// ---------------------------------------------------------------------------
// フォルダ・資料の種類
// ---------------------------------------------------------------------------

func (s *Server) handleCreateDocumentFolder(w http.ResponseWriter, r *http.Request) error {
	var req documents.FolderInput
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	id, err := s.documents.CreateFolder(r.Context(), a, bizActor(r), req)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id})
	return nil
}

func (s *Server) handleUpdateDocumentFolder(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req documents.FolderInput
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	if err := s.documents.UpdateFolder(r.Context(), a, bizActor(r), id, req); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleDeleteDocumentFolder(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindDocumentFolder, id)
}

type categoryReq struct {
	Name      string `json:"name"`
	SortOrder int    `json:"sort_order"`
	Version   int    `json:"version"`
}

func (s *Server) handleCreateDocumentCategory(w http.ResponseWriter, r *http.Request) error {
	var req categoryReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	id, err := s.documents.CreateCategory(r.Context(), a, bizActor(r), req.Name, req.SortOrder)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id})
	return nil
}

func (s *Server) handleUpdateDocumentCategory(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var req categoryReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	a, err := s.documentAccess(r)
	if err != nil {
		return err
	}
	if err := s.documents.UpdateCategory(r.Context(), a, bizActor(r), id, req.Name, req.SortOrder, req.Version); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (s *Server) handleDeleteDocumentCategory(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindDocumentCategory, id)
}
