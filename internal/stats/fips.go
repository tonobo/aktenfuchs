package stats

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// asked limits messages m to the period. Row-level security shows everybody
// only their own chats.
func asked(f model.DocumentFilter, args *db.Args) string {
	from, to := args.Add(day(f.From)), args.Add(day(f.To))
	return `(` + from + `::date is null or m.created_at >= ` + from + `::date) and (` + to + `::date is null or m.created_at < ` + to + `::date + 1)`
}

// read is the CTE of the documents that answers were made from, as far as the
// viewer still sees them.
func read(f model.DocumentFilter, args *db.Args) string {
	return `read as materialized (select d.* from documents d where ` + db.Shown + ` and d.id = any (array(
		select unnest(m.source_documents) from chat_messages m where m.role = 'assistant' and ` + asked(f, args) + `)))`
}

// fips tells a person how they use the chat, and nobody else. The owner chosen
// for the other statistics does not matter: a question can be about all.
func (s *Service) fips(w http.ResponseWriter, r *http.Request) error {
	f, err := filter(r)
	if err != nil {
		return err
	}
	var out model.FipsStats
	err = s.tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var args db.Args
		if err := tx.QueryRow(ctx, `select count(*), count(distinct m.chat_id) from chat_messages m where m.role = 'user' and `+asked(f, &args), args...).
			Scan(&out.Questions, &out.Chats); err != nil {
			return err
		}
		args = nil
		if err := tx.QueryRow(ctx, "with "+read(f, &args)+" select count(*) from read", args...).Scan(&out.Documents); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select coalesce(sum(cost_eur), 0)::numeric(20, 4)::text from ai_usage where user_id = (select app_user())
			and ($1::date is null or at >= $1::date) and ($2::date is null or at < $2::date + 1)`, day(f.From), day(f.To)).Scan(&out.Cost)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}
