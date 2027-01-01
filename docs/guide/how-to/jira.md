# How to connect Jira

Mergepace can hand out your Jira issues as tasks, and moves an issue to done
when its pull request merges. An admin of the repository connects it.

1. On **Work**, under **Tasks come from**, open **Other task tools** and
   press **Connect** on the Jira row.
2. Give your site's address, such as `https://acme.atlassian.net`, and the
   email of the account Mergepace should use.
3. Follow **Make one at id.atlassian.com** and make an API token with that
   account. It has to see the project's issues and be allowed to move them.
4. Paste the token. Mergepace then lists the projects the account can see:
   pick one. It says how many open issues with the label it finds.
5. Press **Connect**. Nothing is saved unless Jira answers and the account
   can see the project.

Put the label (`agent-ready`, unless you changed it) on an issue when it is
ready for an agent. It shows on Work within a minute.
