-- What the assistant may do in a chat. Only the person sets it, and a new chat
-- begins with reading.
alter table chats add column mode text not null default 'read' check (mode in ('read', 'ask', 'edit', 'auto'));
grant update (mode) on chats to aktenfuchs_app;

-- An action belongs to the question, not to the answer: it is written down
-- before anything changes, and stays when the answer is written anew. What was
-- open with the old way of proposing cannot be carried out any more.
alter table chat_actions add column question_id uuid references chat_messages on delete cascade;
update chat_actions a set question_id = m.question_id from chat_messages m where m.id = a.message_id;
alter table chat_actions alter column message_id drop not null;
alter table chat_actions drop constraint chat_actions_message_id_fkey;
alter table chat_actions add constraint chat_actions_message_id_fkey foreign key (message_id) references chat_messages on delete set null;
create index chat_actions_question on chat_actions (question_id);
create index chat_actions_chat on chat_actions (chat_id);
-- What was done with a document can still be read when it is deleted for good.
alter table chat_actions drop constraint chat_actions_document_id_fkey;
alter table chat_actions add constraint chat_actions_document_id_fkey foreign key (document_id) references documents on delete set null;
alter table chat_actions drop constraint chat_actions_kind_check;
alter table chat_actions drop constraint chat_actions_state_check;
update chat_actions set state = 'rejected' where state = 'open';
-- running: begun, and if nothing follows nobody knows how it ended.
alter table chat_actions add constraint chat_actions_state_check check (state in ('open', 'running', 'done', 'failed', 'rejected', 'undoing', 'undone'));
alter table chat_actions add column documents uuid[] not null default '{}'; -- all of them; document_id is the first
update chat_actions set documents = array[document_id] where document_id is not null;
alter table chat_actions add column result jsonb not null default '{}'; -- {failed:[{id,code}], error}
alter table chat_actions add column undo jsonb not null default '[]';   -- requests that take it back
alter table chat_actions add column decided_at timestamptz;
grant update (result, undo, decided_at, summary, documents, payload) on chat_actions to aktenfuchs_app;

drop policy app_insert on chat_actions;
create policy app_insert on chat_actions for insert to aktenfuchs_app with check (
  exists (select 1 from chat_messages m where m.id = chat_actions.question_id and m.chat_id = chat_actions.chat_id and m.role = 'user')
  and message_id is null
  and (document_id is null or exists (select 1 from documents d where d.id = chat_actions.document_id)));

-- Those who edit a business but do not manage it do not see its webhooks. That
-- there is one they have to know, because filing sends the document there.
create function app_hooks_of(p_documents uuid[]) returns table (id uuid, address text)
language sql stable security definer set search_path = public, pg_temp as $$
  select w.id, md5(w.url) from webhooks w where w.enabled and w.tenant_id = any (app_edit_tenants())
    and w.tenant_id in (select d.tenant_id from documents d where d.id = any (p_documents))
$$;
revoke all on function app_hooks_of(uuid[]) from public;
grant execute on function app_hooks_of(uuid[]) to aktenfuchs_app;
alter function app_hooks_of(uuid[]) owner to aktenfuchs_internal;
