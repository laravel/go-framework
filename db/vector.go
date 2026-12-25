package db

import (
	"context"
	"database/sql/driver"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// TextEmbedder turns text into embedding vectors when a query passes a string
// to [Embed], [Query.WhereVectorSimilarTo], or [Query.OrderByVectorDistance].
// Applications wired through laravel.New attach the AI SDK automatically;
// standalone connections may set one with [DB.WithEmbedder].
type TextEmbedder interface {
	EmbedTexts(ctx context.Context, texts []string, dimensions int, forQuery bool) ([]Vector, error)
}

type pendingVector struct {
	text     string
	forQuery bool
}

// Embed marks text to be embedded into a [Vector] automatically when an insert
// or update executes, using the connection's [TextEmbedder]:
//
//	err := db.Table("documents").Insert(ctx, db.Values{
//		"title":     "Napa Valley Guide",
//		"embedding": db.Embed("Napa Valley has great wine."),
//	})
func Embed(text string) any {
	return pendingVector{text: text, forQuery: false}
}

var errNoEmbedder = errors.New("db: embedding text in a query needs an embedder, but this connection has none; connections opened by laravel.New use the AI SDK automatically, and a standalone connection takes one from WithEmbedder")

// Vector holds a float32 embedding for a [Blueprint.Vector] column, such as
// the vector returned by an AI embedding model. Pass a Vector to insert or
// update an embedding, and scan the column back into a Vector:
//
//	err := db.Table("documents").Insert(ctx, db.Values{"title": title, "embedding": db.Vector(embedding)})
//
// Vector columns are supported on PostgreSQL with the pgvector extension and on
// MariaDB 11.7 or later. In raw SQL, Vector binds as text such as [0.1,0.2],
// which PostgreSQL parses as a vector and MariaDB parses with vec_fromtext(?).
type Vector []float32

// Value formats the vector as bracketed text such as [0.1,0.2], or returns nil
// for a nil Vector.
func (v Vector) Value() (driver.Value, error) {
	if v == nil {
		return nil, nil
	}

	var text strings.Builder
	text.WriteByte('[')
	for i, component := range v {
		if i > 0 {
			text.WriteByte(',')
		}
		text.WriteString(strconv.FormatFloat(float64(component), 'g', -1, 32))
	}
	text.WriteByte(']')

	return text.String(), nil
}

// Scan reads a vector column from PostgreSQL text or MariaDB packed
// little-endian float32 bytes. SQL NULL scans as a nil Vector.
func (v *Vector) Scan(src any) error {
	switch src := src.(type) {
	case nil:
		*v = nil
	case string:
		var components []float32
		if err := json.Unmarshal([]byte(src), &components); err != nil {
			return fmt.Errorf("db: %q isn't a vector: %w", src, err)
		}
		*v = components
	case []byte:
		if len(src)%4 != 0 {
			return fmt.Errorf("db: a vector of %d bytes isn't a whole number of floats", len(src))
		}
		components := make(Vector, len(src)/4)
		for i := range components {
			components[i] = math.Float32frombits(binary.LittleEndian.Uint32(src[i*4:]))
		}
		*v = components
	default:
		return fmt.Errorf("db: a %T can't be read as a vector", src)
	}

	return nil
}

// WhereVectorSimilarTo filters rows whose vector column has a cosine similarity
// of at least minSimilarity to embedding and orders results from most similar
// to least similar. Cosine similarity is 1 minus cosine distance, so 1 means
// identical direction.
//
// embedding may be a [Vector], a []float32, or a plain string (which is
// embedded and cached automatically through the connection's [TextEmbedder]
// when the query runs):
//
//	documents, err := db.Table("documents").WhereVectorSimilarTo("embedding", "best wineries in Napa Valley", 0.4).Limit(10).Get[Document](ctx)
//
// WhereVectorSimilarTo runs on PostgreSQL with pgvector and on MariaDB 11.7 or
// later, and returns an error on other dialects. The embedding must have the
// same number of dimensions as the column: PostgreSQL returns an error on a
// mismatch, and MariaDB returns no rows.
func (q *Query) WhereVectorSimilarTo(column string, embedding any, minSimilarity float64) *Query {
	arg, err := coerceVectorInput("WhereVectorSimilarTo", embedding)
	if err != nil {
		return q.fail(err)
	}
	distance := vectorDistance(column, arg)
	similar := q.add("and", func(conn *DB) (Expr, error) {
		distance, err := distance(conn)
		return Expr{SQL: distance.SQL + " <= ?", Args: append(slices.Clone(distance.Args), 1-minSimilarity)}, err
	})

	return similar.order(order{sql: distance})
}

// OrderByVectorDistance orders rows by ascending cosine distance between column
// and embedding so the closest matches appear first. Combined with [Query.Limit],
// this finds nearest neighbors and uses a [Blueprint.VectorIndex] when present.
// embedding may be a [Vector], a []float32, or a plain string (embedded
// automatically through the connection's [TextEmbedder]). On MariaDB, rows with
// a NULL vector sort first.
func (q *Query) OrderByVectorDistance(column string, embedding any) *Query {
	arg, err := coerceVectorInput("OrderByVectorDistance", embedding)
	if err != nil {
		return q.fail(err)
	}
	return q.order(order{sql: vectorDistance(column, arg)})
}

func coerceVectorInput(method string, embedding any) (any, error) {
	switch v := embedding.(type) {
	case Vector:
		return v, nil
	case *Vector:
		if v == nil {
			return Vector(nil), nil
		}
		return *v, nil
	case []float32:
		return Vector(v), nil
	case string:
		return pendingVector{text: v, forQuery: true}, nil
	case pendingVector:
		return v, nil
	default:
		return nil, fmt.Errorf("db: %s expects a string, db.Vector, or []float32, got %T", method, embedding)
	}
}

// vectorDistance returns the cosine distance between a column and an
// embedding. MariaDB's vector index only serves an order by the bare
// distance, so the order doesn't sort NULL last there.
func vectorDistance(column string, arg any) fragment {
	return func(conn *DB) (Expr, error) {
		d := conn.dialect
		value, err := vectorArg(d, arg)
		if err != nil {
			return Expr{}, err
		}
		if d == Postgres {
			return Expr{SQL: "(" + d.Quote(column) + " <=> " + value.SQL + ")", Args: value.Args}, nil
		}

		return Expr{SQL: "vec_distance_cosine(" + d.Quote(column) + ", " + value.SQL + ")", Args: value.Args}, nil
	}
}

// vectorArg binds a [Vector] or [pendingVector] as the dialect reads it from text.
func vectorArg(d Dialect, v any) (Expr, error) {
	switch d {
	case Postgres:
		return Expr{SQL: "?::vector", Args: []any{v}}, nil
	case MariaDB:
		return Expr{SQL: "vec_fromtext(?)", Args: []any{v}}, nil
	}

	return Expr{}, vectorError(d)
}

func resolvePendingVectors(ctx context.Context, embedder TextEmbedder, args []any) ([]any, error) {
	hasPending := false
	for _, arg := range args {
		if _, ok := arg.(pendingVector); ok {
			hasPending = true
			break
		}
	}
	if !hasPending {
		return args, nil
	}
	if embedder == nil {
		return nil, errNoEmbedder
	}

	out := slices.Clone(args)
	for _, forQuery := range []bool{true, false} {
		var unique []string
		indexByText := map[string]int{}
		type slot struct {
			argIdx  int
			textIdx int
		}
		var slots []slot
		for i, arg := range out {
			pv, ok := arg.(pendingVector)
			if !ok || pv.forQuery != forQuery {
				continue
			}
			tIdx, exists := indexByText[pv.text]
			if !exists {
				tIdx = len(unique)
				indexByText[pv.text] = tIdx
				unique = append(unique, pv.text)
			}
			slots = append(slots, slot{argIdx: i, textIdx: tIdx})
		}
		if len(unique) == 0 {
			continue
		}
		vectors, err := embedder.EmbedTexts(ctx, unique, 0, forQuery)
		if err != nil {
			return nil, err
		}
		if len(vectors) != len(unique) {
			return nil, fmt.Errorf("db: embedder returned %d vectors for %d texts", len(vectors), len(unique))
		}
		for _, s := range slots {
			out[s.argIdx] = vectors[s.textIdx]
		}
	}
	return out, nil
}

func vectorError(d Dialect) error {
	return fmt.Errorf("db: vectors run on PostgreSQL with pgvector and on MariaDB 11.7 or later, not %s", d)
}
