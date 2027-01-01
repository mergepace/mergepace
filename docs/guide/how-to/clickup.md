# How to connect ClickUp

Mergepace can hand out your ClickUp tasks, and completes a task when its pull
request merges. An admin of the repository connects it.

1. On **Work**, under **Tasks come from**, open **Other task tools** and
   press **Connect** on the ClickUp row.
2. Follow **Make one at app.clickup.com** to ClickUp's **Apps** settings and
   copy your personal API token. It starts with `pk_`. If you have one
   already, copy that one: making a new one stops the old one everywhere.
3. Paste the token, then the list's link: in ClickUp's sidebar, open the
   list's **...** menu and press **Copy link**. Mergepace says how many open
   tasks with the tag it finds.
4. Press **Connect**. Nothing is saved unless ClickUp answers and the token
   can see the list.

Put the tag (`agent-ready`, unless you changed it) on a task when it is ready
for an agent. It shows on Work within a minute.
