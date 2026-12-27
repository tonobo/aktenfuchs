package tools

import (
	"context"
	"regexp"
	"strconv"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/model"
)

// Reminders, relations, and the people one can share with.
var (
	smallTools = []changeTool{{SetReminder, aboutReminder, planReminder}, {LinkDocuments, aboutLink, planLink}}
	smallLooks = []lookTool{{ListReminders, aboutReminders, listReminders}, {ListPeople, aboutPeople, listPeople}}
)

// mailAddress finds one in the name of somebody who has given no other.
var mailAddress = regexp.MustCompile(`(\S+)@\S+`)

func aboutPeople(*Vocabulary, Scope) *model.ToolDef {
	return define(ListPeople, "Lists the people, families, businesses and groups that a document can be shared with or given to, with their ids. own marks the archive of the person who asks.", []string{}, object{})
}

func listPeople(ctx context.Context, b *Box, _ Call) (out Output, err error) {
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		out.Names, err = loadPeople(ctx, tx)
		return err
	})
	if len(out.Names) > maxNames {
		out.Names, out.Note = out.Names[:maxNames], "Only the first "+strconv.Itoa(maxNames)+" are listed. If somebody is missing, the person has to share it in the app."
	}
	return out, err
}

// loadPeople reads the tenants that GET /directory offers for sharing.
func loadPeople(ctx context.Context, tx pgx.Tx) ([]Name, error) {
	rows, err := tx.Query(ctx, `select t.id, t.name, t.user_id is not distinct from app_user() from app_directory() t
		where (t.kind <> 'virtual' or t.id = any (app_read_tenants()))
			and (t.user_id is null or t.user_id in (select id from app_directory_users()))
		order by lower(t.name), t.id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Name, error) {
		n := Name{Kind: kindTarget}
		err := r.Scan(&n.ID, &n.Name, &n.Own)
		n.Name = oneLine(mailAddress.ReplaceAllString(n.Name, "$1"), maxNote)
		return n, err
	})
}
