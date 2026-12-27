-- Statistics for each person.
--
-- What somebody asks costs something, and a row of ai_usage with a user_id says
-- when. All members of a tenant could read it, and a manager of a person's
-- documents saw it in the sums. Now everybody sees the use for the documents
-- (made by jobs, without a user) and what they have used themselves. Sums over
-- other people need a function that says who may ask.
drop policy app_read on ai_usage;
create policy app_read on ai_usage for select to aktenfuchs_app using (
  tenant_id = any ((select app_read_tenants())::uuid[]) and (user_id is null or user_id = (select app_user())));
