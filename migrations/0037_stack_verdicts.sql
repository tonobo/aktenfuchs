-- What the small model thinks of a stack that aktenfuchs asks about. It joins
-- nothing by itself, it only sorts the questions.
alter table stack_proposals
  add column verdict  text check (verdict in ('yes', 'no', 'unsure')),
  add column asked    integer not null default 0, -- useless answers
  add column tried_at timestamptz,                -- the last time that the provider could not answer
  -- The order that was found, for the model may have changed it in "documents".
  add column found    uuid[];
-- A stack that a person has joined as it was proposed is kept as "accepted", so
-- that this can be undone.
alter table stack_proposals drop constraint stack_proposals_state_check;
alter table stack_proposals add constraint stack_proposals_state_check check (state in ('open', 'joined', 'accepted'));
