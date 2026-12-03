package store

import (
	"context"
	"database/sql"

	"github.com/michaelyang12/spindle/internal/contract"
)

// AffinityModel reads the weights from the affinity_weights view, the one
// place they live, with the formula they fill in.
func AffinityModel(ctx context.Context, q Querier) (contract.AffinityModel, error) {
	var w contract.AffinityWeights
	err := q.QueryRowContext(ctx, `SELECT saved, per_playlist, playlist_cap, saved_album, followed_artist,
		top_short, top_medium, top_long, per_play, play_cap, play_decay_days FROM affinity_weights`).
		Scan(&w.Saved, &w.PerPlaylist, &w.PlaylistCap, &w.SavedAlbum, &w.FollowedArtist,
			&w.TopShort, &w.TopMedium, &w.TopLong, &w.PerPlay, &w.PlayCap, &w.PlayDecayDays)
	if err != nil {
		return contract.AffinityModel{}, err
	}
	return contract.NewAffinityModel(w), nil
}

// UserVersion is the database's migration version (PRAGMA user_version).
func UserVersion(ctx context.Context, q Querier) (int, error) {
	var v int
	err := q.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&v)
	return v, err
}

// Describe lists the tables and views in contract.SchemaTablesOrder (tables
// before views, then by name) with their columns, primary keys, foreign
// keys, CREATE statements and the descriptions in tableDocs.
func Describe(ctx context.Context, q Querier) ([]contract.SchemaTable, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, type, sql FROM sqlite_schema
		WHERE type IN ('table', 'view') AND name NOT LIKE 'sqlite_%' ORDER BY type, name`)
	if err != nil {
		return nil, err
	}
	var out []contract.SchemaTable
	for rows.Next() {
		var t contract.SchemaTable
		var ddl sql.NullString
		if err := rows.Scan(&t.Name, &t.Kind, &ddl); err != nil {
			rows.Close()
			return nil, err
		}
		if ddl.Valid {
			t.SQL = &ddl.String
		}
		if doc, ok := tableDocs[t.Name]; ok {
			t.Description = &doc
		}
		out = append(out, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Columns, out[i].PrimaryKey, err = columns(ctx, q, out[i].Name); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// columns reads a table's columns in definition order, and its primary key
// columns in key order ([] for views and tables without one).
func columns(ctx context.Context, q Querier, table string) ([]contract.SchemaColumn, []string, error) {
	refs, err := foreignKeys(ctx, q, table)
	if err != nil {
		return nil, nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT name, type, "notnull", pk FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var out []contract.SchemaColumn
	keyed := map[int]string{}
	for rows.Next() {
		var c contract.SchemaColumn
		var typ string
		var pk int
		if err := rows.Scan(&c.Name, &typ, &c.NotNull, &pk); err != nil {
			return nil, nil, err
		}
		if typ != "" {
			c.Type = &typ
		}
		if pk > 0 {
			keyed[pk] = c.Name
		}
		c.References = refs[c.Name]
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	key := make([]string, 0, len(keyed))
	for i := 1; i <= len(keyed); i++ {
		key = append(key, keyed[i])
	}
	return out, key, nil
}

// foreignKeys maps each referencing column of table to the column it points
// to. A foreign key that names no parent column points to the parent's
// primary key (its rowid when it has none).
func foreignKeys(ctx context.Context, q Querier, table string) (map[string]*contract.ColumnRef, error) {
	rows, err := q.QueryContext(ctx, `SELECT f."from", f."table", coalesce(f."to", p.name, 'rowid')
		FROM pragma_foreign_key_list(?) f
		LEFT JOIN pragma_table_info(f."table") p ON f."to" IS NULL AND p.pk = f.seq + 1`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := map[string]*contract.ColumnRef{}
	for rows.Next() {
		var from string
		var ref contract.ColumnRef
		if err := rows.Scan(&from, &ref.Table, &ref.Column); err != nil {
			return nil, err
		}
		refs[from] = &ref
	}
	return refs, rows.Err()
}
