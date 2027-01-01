# How to connect Linear

Mergepace can hand out your Linear issues as tasks, and moves an issue to
done when its pull request merges. An admin of the repository connects it.

1. On **Work**, under **Tasks come from**, open **Other task tools** and
   press **Connect** on the Linear row.
2. Follow **Make one at linear.app** to Linear's **Security & access** page
   and create a personal API key with the **Read** and **Write** permissions.
   If you limit it to some teams, include the one you want here.
3. Paste the key. Mergepace then lists the teams the key can see: pick one.
   It says how many open issues with the label it finds.
4. Press **Connect**. Nothing is saved unless Linear answers and the key can
   see the team.

Put the label (`agent-ready`, unless you changed it) on an issue when it is
ready for an agent. It shows on Work within a minute.
