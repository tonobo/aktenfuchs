-- Files that a password or restrictions protect. The original stays as it came.
-- What people open first is the readable copy beside it, the archive version.

-- none: looked at, and there is nothing. null: nobody has looked yet; the sweep
-- of package ingest does.
alter table document_files add column protection text check (protection in ('none', 'restricted', 'password'));

grant update (protection) on document_files to aktenfuchs_app;
create policy app_update on document_files for update to aktenfuchs_app
  using (role = 'original' and tenant_id = any ((select app_edit_tenants())::uuid[]))
  with check (role = 'original' and tenant_id = any ((select app_edit_tenants())::uuid[]));

-- A password can be meant for the attachments of one sender: an address, or a
-- domain with @ in front. Without one it is tried on everything.
alter table pdf_passwords add column sender text not null default '';
