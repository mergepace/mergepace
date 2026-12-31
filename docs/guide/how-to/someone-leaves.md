# How to handle someone leaving

When a person leaves, what they set up keeps working only while they still
have access. Remove their access first; the rest follows.

If your workspace [keeps people in sync](../../company-sign-in.md#keep-people-in-sync)
with your company, turning someone off there signs them out here and removes
the role given to them. An Owner keeps the role until another Owner removes
it on **People**. Their access on GitHub or GitLab stays until you take
it away there: the **People** page says who still has it.

1. **See what they own.** Open the **People** page of the workspace
   ([How to give people a role](people.md#see-what-each-person-owns)):
   under their name it lists the launchers they added, the access keys they
   made and the connections they added, each with a link to where to
   handle it. The steps below say how.
2. **Remove their write access** to the repository on the code host. Then:
   - the repository access keys they made stop working, and the Agents page
     says "Stopped: … no longer has write access";
   - their computers' own keys (from `mergepace login`) stop working for
     that repository;
   - the launchers they added stop starting agents there, and the Agents page
     says "Stopped: … who added it, no longer has write access".
3. **Set their launchers up again.** On the repository's **Agents** page,
   open **Builders** (or **Reviewers**) and, under **How they
   start**, press **Set up again** on each stopped
   launcher. Its form opens filled in with everything it had; give your
   own token (or, for a webhook, Mergepace makes a new secret and shows it
   once), then **Save and test**. The new launcher is yours, and Mergepace
   removes the old one and its secret: their secret is never shown or
   handed to anyone. If the old one can't be removed, the page says so:
   open **More** on its row and press **Remove**
   ([details](../../launchers/README.md#when-the-person-who-added-a-launcher-leaves)).
   - A launcher of the repository is set up again by the repository's
     admins.
   - A launcher set at the workspace (its row says "From workspace …")
     is set up again by an admin of the workspace, from any of its
     repositories' **Agents** pages. The new one is saved at the workspace, so
     every repository it served keeps it. Anyone else sees "Ask an admin
     of … to set it up again." It isn't tested from one repository:
     Mergepace starts agents with it on its next run.
4. **Cancel any access key you want stopped now.** On the repository's **Agents** page, open **Access keys**, press **Cancel this key**
   on it, then **Cancel the key** to confirm. The agent is told to make a new one.
   Approvals made through that key stop counting at once. Other access keys
   keep working.
5. **Check access keys made by an admin.** A repository-owned access key keeps
   working for 7 days after its maker loses admin access. Cancel it on the
   same page if it must stop sooner.
6. **Move their scheduled tasks.** A scheduled task that person made on a
   platform still runs, on their plan, until you delete or pause it there.
   Pause everything doesn't stop it either: see
   [How to pause everything](pause-everything.md).
7. **Connect documents again.** A document connection they made with
   **Connect with Google** reads with their own Google account, so it
   stops once they have no role left in the workspace (removed on the **People** page, or from the organization on GitHub). Today and
   the workspace's **Knowledge › Documents** say so; an admin presses
   **Choose documents in Google** on its row there. Until then agents get the text read
   before ([details](../../doc-sources/googledocs.md)).
8. **Their own computer.** If they ran a worker on it, that key is theirs:
   remove the access above, and ask them to run `mergepace logout` when
   they can.

Next: [How to rotate keys and secrets](rotate-keys.md), or
[Troubleshooting](../troubleshooting.md).
