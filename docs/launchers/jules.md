# Jules

Jules starts by itself when an issue gets the label `jules`. You connect
Jules' GitHub app to the repository once. Then Mergepace adds the label to a
free task for you, so you paste no key and no address.

## Set it up

1. **Connect Jules to your repository.** In Jules, give its GitHub app
   access to the repository you want it to work on.

2. **Let Mergepace hand it tasks.** On the Agents page, press **Add an agent**
   and pick Jules. The label `jules` is already filled in: press **Save and
   test**. Mergepace checks that it may manage labels first: if it can't yet,
   it says to turn on Issues: write (Setup, Optional). Then, when a task is
   free, Mergepace adds the label `jules` to the issue and Jules starts.
   Mergepace counts Jules' pull requests as agent work.

   To add it from a script, use the API instead (`POST /api/v1/launchers`
   with `{"repo": "<owner>/<name>", "kind": "issue_label", "url": "jules"}`;
   see [Start by a label](issue-label.md)).

## Tips

- Check that Jules' GitHub app can see this repository.
- Check that Mergepace may manage labels (Setup, Optional).
- Open the issue: it should carry the label `jules`.

## How Mergepace counts its work

When a task is free, Mergepace:

1. picks the task it would hand to any connected agent;
2. claims it under the name `jules`;
3. adds the label `jules` to that issue.

While Jules is turned on, the `jules` label counts as taken, so no other agent
is handed an issue that carries it. Pull requests that Jules opens count as
agent work.

Adding the label needs the optional **Issues: write** permission for the
Mergepace GitHub App (Setup, Optional). Without it, Mergepace can't add the
label: adding the connection says so, and a connection whose permission was
taken away later is marked broken. Turn the permission on, then add or test
the connection again.

Mergepace starts builders only: Jules never reviews or approves.
