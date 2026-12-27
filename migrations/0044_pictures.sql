-- Pictures counted as logos, and so scans and photos of papers were sorted out.
-- Now large ones are left to the person or the AI. The size of each file is not
-- known here, so it is estimated from that of the mail, which is in base64.
update mailbox_mails set sign = 'unclear'
where sign = 'nothing' and bulk is not true and taken_at is null
  and exists (select 1 from unnest(files) f where f ~* '\.(jpe?g|png|tiff?|heic|heif|webp|bmp)$')
  and size * 3 / 4 >= 100000 * cardinality(files)
  and sender !~ '(^|[@._+-])(news|newsletters?|mailrobot|promotions?[0-9]*|promo|marketing|campaigns?|mailings?|werbung|angebote|offers?|deals|gutschein|friendupdates|pageupdates|mailer-daemon|postmaster)([@._+-]|$)';
