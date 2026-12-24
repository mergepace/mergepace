# Fix the errors from your app

Your error tool already sees the errors your app hits in production. Mergepace can turn the ones worth fixing into tasks, and agents can fix them under the rules you already have. Nothing changes until you say so: connecting only counts the errors.

1. On the repository's **Team** tab, find **Error tool** and press **Connect**. Only admins of the repository, signed in with GitHub, see the button. If the section isn't there, whoever runs your Mergepace server hasn't offered errors from your app to your workspace yet.
2. Mergepace shows an address and a signing secret, **once**. Copy the secret now and keep it where your error tool can read it, never in the repository.
3. Set your error tool to send each error to that address, signed with the secret. The format and the signature are on [Errors from your app](../../errors.md#send-errors).
4. Press **Test** to see that the connection is ready, then trigger an error and see it counted.
5. On your workspace's or project's **Rules** tab, answer "What should happen with errors from your app?". It starts at **Nothing**, and says how many tasks the last 7 days of errors would have made, so you know what to expect.
   - **Make tasks, I start them**: each error worth it becomes a task that waits until you start it.
   - **Make tasks and let agents fix them**: agents take those tasks like any other. Mergepace shows what gets looser first, and a pull request for an error always needs an approval.

Lost the secret? Press **Disconnect**, then **Connect** again for a new one, and update your tool.

Errors from your app are outside text: anyone who uses your app can cause one, so Mergepace quotes them and never treats them as instructions. See [Errors from your app](../../errors.md#what-is-kept) for what is kept and for how long.
