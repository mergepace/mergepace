# Fix errors from your app

Send the errors your app hits in production from Sentry to Mergepace, so each new kind can become a task. Connecting changes nothing by itself: errors are only counted until you pick what should happen with them on **Rules** ([Errors from your app](../../errors.md)).

## In Sentry

1. Open **Settings › Developer Settings** and press **Create New Integration › Internal Integration**.
2. Name it "Mergepace". For **Webhook URL**, paste your repository's address: `https://<your Mergepace>/api/v1/errors/sentry/<owner>/<name>`.
3. Turn on **Alert Rule Action**. Under **Permissions**, leave everything at *No Access* except **Issue & Event: Read**.
4. Save. Copy the **Client Secret** the page shows.
5. Open **Alerts**, make or edit an issue alert rule, and under **Then perform these actions** add **Send a notification via Mergepace**. Use the rule's own filter to send only the errors you care about (for example, new issues in production).

## In Mergepace

1. On **Team**, under More, open the **Error tool** card, choose Sentry and paste the Client Secret.
2. Press **Test**, then send a test alert from Sentry's rule page.

## What happens next

Each alert is counted once, under its issue's group, so a new version doesn't make a second kind. What Sentry knows about people and requests is never read. If an alert is refused, check the address, the client secret and that the rule sends alerts from your integration; the answers are listed on [Errors from your app](../../errors.md).
