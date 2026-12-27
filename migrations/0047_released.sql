-- Whoever has taken the mails of a mailbox for the first time has released it:
-- new ones that fit are filed at once, as a mailbox released from now on does.
update channels set auto_file = 'always' where choosing_since is not null and auto_file = 'off' and config ->> 'choose' = 'true';
