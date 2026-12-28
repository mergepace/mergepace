# Fix errors from your app

Send the errors your app hits in production to Mergepace, so each new kind can become a task an agent fixes. Connecting changes nothing by itself: errors are only counted until you pick what should happen with them.

1. On the repository, open **Work**, then **Errors from your app** under **Where tasks come from**.
2. Press **Connect**. It shows an address and a signing secret, once: copy both now.
3. Have your app or your error tool post each error to that address, signed with the secret. [Errors from your app](../../errors.md#send-errors) has the format and a ready example with `curl`.
4. Press **Test** to see that the connection is ready.
5. When the first errors are counted, pick what happens with them in the same panel: *Make tasks, I start them* or *Let agents fix them*.

If an error is refused, the answer says why; all of them are listed on [Errors from your app](../../errors.md#what-the-answers-mean).
