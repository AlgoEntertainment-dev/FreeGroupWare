package search

import (
	"context"
	"database/sql"
	"errors"

	"gyomu/app/internal/documents"
	"gyomu/app/internal/links"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/store"
)

// 共有資料・リンク。
func init() {
	Register(Kind{
		Name: "document", Label: "共有資料", Table: "document", Alias: "d", Order: 600,
		Modules: []string{modules.Documents}, Perms: []string{rbac.PermDocumentRead}, SoftDelete: true,
		Visible: visibleDocuments, Build: buildDocuments,
		Refs:     []Ref{{"document_folder", refIn("document", "folder_id")}, {"document_category", refIn("document", "category_id")}},
		Statuses: options(mapLabel(documentLabels), "published"),
		Facets:   []string{facetDate, facetStatus, facetCreator},
	})
	Register(Kind{
		Name: "link", Label: "リンク", Table: "link", Alias: "l", Order: 610,
		Modules: []string{modules.Links}, Perms: []string{rbac.PermLinkRead}, SoftDelete: true,
		Visible: func(env *Env) (Pred, error) {
			a, err := env.links()
			if errors.Is(err, rbac.ErrForbidden) {
				return noRows(), nil
			}
			if err != nil {
				return Pred{}, err
			}
			w, args := links.VisibilityClause(a)
			return Pred{Where: w, Args: args}, nil
		},
		Build:    buildLinks,
		Refs:     []Ref{{"link_category", refIn("link", "category_id")}},
		Statuses: options(mapLabel(linkLabels), "enabled", "disabled"),
		Facets:   []string{facetDate, facetStatus, facetCreator},
	})
}

var (
	documentLabels = map[string]string{"published": "公開"}
	linkLabels     = map[string]string{"enabled": "有効", "disabled": "無効"}
)

// visibleDocuments は、共有資料の一覧と同じ条件（documents.ResolveAccess と VisibilityClause。いまの版のある資料だけ）。
func visibleDocuments(env *Env) (Pred, error) {
	a, err := env.documents()
	if errors.Is(err, rbac.ErrForbidden) {
		return noRows(), nil
	}
	if err != nil {
		return Pred{}, err
	}
	w, args, err := documents.VisibilityClause(env.ctx, env.q, a)
	if err != nil {
		return Pred{}, err
	}
	return Pred{Where: w + " AND EXISTS (SELECT 1 FROM document_version dvx WHERE dvx.document_id = d.id AND dvx.version_no = d.current_version)",
		Args: args}, nil
}

func buildDocuments(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	docs, err := selectDocs(ctx, q, `SELECT d.id, d.title, d.description, COALESCE(fo.name, ''), COALESCE(c.name, ''), d.status,
        d.created_by, d.updated_at, d.deleted_at IS NOT NULL,
        COALESCE((SELECT v.original_name FROM document_version v WHERE v.document_id = d.id AND v.version_no = d.current_version), '')
      FROM document d
      LEFT JOIN document_folder fo ON fo.id = d.folder_id
      LEFT JOIN document_category c ON c.id = d.category_id
      WHERE {SEL}`, "d", sel, func(sc scanner) (*Doc, error) {
		doc := &Doc{Kind: "document"}
		var title, desc, folder, category, status, file string
		var creator sql.NullInt64
		if err := sc.Scan(&doc.ID, &title, &desc, &folder, &category, &status, &creator, &doc.UpdatedAt, &doc.Deleted, &file); err != nil {
			return nil, err
		}
		doc.Title, doc.Counterparty, doc.Date = title, file, jstDate(doc.UpdatedAt)
		doc.Status, doc.StatusLabel, doc.CreatorID = status, mapLabel(documentLabels)(status), nid(creator)
		doc.Link = "/documents"
		doc.add("資料名", title)
		doc.add("説明", desc)
		doc.add("フォルダ", folder)
		doc.add("資料の種類", category)
		return doc, nil
	})
	if err != nil || len(docs) == 0 {
		return docs, err
	}
	ids := docIDs(docs)
	tags, err := children(ctx, q, `SELECT document_id, tag FROM document_tag WHERE document_id IN (SELECT value FROM json_each(?))
        ORDER BY document_id, tag`, ids, 1)
	if err != nil {
		return nil, err
	}
	versions, err := children(ctx, q, `SELECT document_id, original_name, note FROM document_version
        WHERE document_id IN (SELECT value FROM json_each(?)) ORDER BY document_id, version_no DESC`, ids, 2)
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		d.add("タグ", joinRows(tags[d.ID], nil))
		d.add("ファイル名", joinRows(versions[d.ID], func(r []string) []string { return r[:1] }))
		d.add("版のメモ", joinRows(versions[d.ID], func(r []string) []string { return r[1:] }))
	}
	return docs, nil
}

func buildLinks(ctx context.Context, q store.Queryer, sel Selector) ([]*Doc, error) {
	return selectDocs(ctx, q, `SELECT l.id, l.title, l.url, l.description, COALESCE(c.name, ''), l.enabled, l.created_by, l.updated_at,
        l.deleted_at IS NOT NULL
      FROM link l LEFT JOIN link_category c ON c.id = l.category_id WHERE {SEL}`, "l", sel, func(sc scanner) (*Doc, error) {
		d := &Doc{Kind: "link"}
		var title, url, desc, category string
		var enabled bool
		var creator sql.NullInt64
		if err := sc.Scan(&d.ID, &title, &url, &desc, &category, &enabled, &creator, &d.UpdatedAt, &d.Deleted); err != nil {
			return nil, err
		}
		d.Title, d.Counterparty, d.Date, d.CreatorID = title, category, jstDate(d.UpdatedAt), nid(creator)
		d.Status = "enabled"
		if !enabled {
			d.Status = "disabled"
		}
		d.StatusLabel = linkLabels[d.Status]
		d.Link = "/links"
		d.add("表示名", title)
		d.add("URL", url)
		d.add("説明", desc)
		d.add("分類", category)
		return d, nil
	})
}
