-- The AI took mails for nothing that only pass on a scan or a photo and do not
-- say so. It is asked once more about those with such a file.
update mailbox_mails set verdict = null, asked = 0
where verdict in ('nothing', 'unsure') and decision is null and taken_at is null and batch is null
  and exists (select 1 from unnest(files) f where f ~* '\.(pdf|jpe?g|png|tiff?|heic|heif|webp|bmp)$');
