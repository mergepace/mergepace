# Fix errors from your app

Mergepace can count the errors your app hits in production and turn them into tasks. It changes nothing until you say so.

1. Open **Team** and find **Error tool** under More. Press **Connect**.
2. Copy the address and the signing secret. The secret is shown once.
3. Set your error tool to post each error to that address, signed with the secret ([how to sign](../../errors.md)).
4. Press **Test** to check the connection is ready.
5. Open **Rules** and answer **What should happen with errors from your app?** The page says how many tasks the last 7 days of errors would have made, so you can choose with a number in front of you.

Start with *Make tasks, I start them* to see the tasks before agents touch them. *Make tasks and let agents fix them* asks you first, because agents then start work from your app's errors.

If the question isn't on Rules, your server's file doesn't offer it to your organization yet: ask whoever runs Mergepace.
