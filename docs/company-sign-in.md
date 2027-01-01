# Company sign-in

"Sign in with your company" lets people sign in to Mergepace with their
company's own sign-in (Microsoft Entra, Google Workspace, Okta, or any
other that speaks OpenID Connect), not only with their code host account.
It follows the access design ([docs/design/access](design/access/README.md),
"Identity providers").

An owner of a connected account on GitHub sets it up on the workspace's
**People** tab, under **Members sign in with …** ([How to give people a
role](guide/how-to/people.md#let-members-sign-in-with-your-company)). An Owner
gives a group of the company a role there too.

On a server that sells plans, setting one up for the first time needs a
plan that includes company sign-in. Without one, **Members sign in with …**
says so in place of the form, with **Open Settings › Plan**; an admin of
the workspace changes the plan there. A server that sells no plans,
like one you run for yourself, offers it to everyone. A sign-in set up
earlier keeps working whatever the plan: its owners can still change and
remove it, and **Require this sign-in** stays as it was.

## What you give

| Setting | What it is |
| --- | --- |
| **Sign-in address** | Your company's sign-in (issuer) address, `https://`. Mergepace reads everything else from it (its `/.well-known/openid-configuration`). |
| **Client ID** and **Client secret** | The app you made for Mergepace at your company's sign-in. Its return address is the one the People tab shows. The secret is kept sealed and never shown again. |
| **Allowed tenants** | Only for a sign-in that serves several companies (a Microsoft Entra app for "any organization"): the tenant IDs whose people may sign in, one per line. Such a sign-in can't be used without them. |
| **Allowed domains** | Leave empty to let in everyone your sign-in lets in. Otherwise only people of these domains, one per line (for example `example.com`; a subdomain isn't included). Microsoft Entra doesn't send a domain, so with Entra use **Allowed tenants** instead: with allowed domains set, Entra people are refused. |
| **Group claim** | The claim that lists a person's groups: `groups` unless your sign-in uses another. |

**Group claim** is under **More settings**. **Save** reads your sign-in's
settings first and refuses to save one it can't read; **Test** does only
that.

## Require this sign-in

With **Require this sign-in** on, a role given in Mergepace at the
workspace counts only when the person also signed in through your
company's sign-in in the same session. Roles from GitHub are unchanged. It
is off unless an owner turns it on; turning it off shows a **Looser:** line
first.

## Changing or removing it

Changing the sign-in address or the allowed tenants ends every group grant
that came through the old sign-in and the sign-ins made through it; the
People tab lists those grants before it saves. A new client ID or secret
keeps them. Removing the sign-in ends them too. Every change is in the
workspace's audit log.

## What Mergepace checks

- The sign-in is one Mergepace started: its state, its PKCE code and its
  nonce must match, so a sign-in started elsewhere is refused.
- The ID token is signed by your sign-in's published keys (RS256 or
  ES256), is from your sign-in's issuer, for Mergepace's client ID, and
  hasn't expired.
- **Tenants.** With allowed tenants, the token's tenant must be one of
  them, and the token must come from that tenant's own issuer. A person is
  then known by their tenant and object ID, which don't change.
- **Domains.** With allowed domains, the person's domain is the token's
  hosted domain (`hd`, as Google Workspace sends it), or, without one, the
  domain of their email when the sign-in says that email is verified. A
  token with neither is refused. Microsoft Entra tokens usually carry
  neither, so with Entra, set **Allowed tenants** instead of allowed
  domains: with allowed domains set, Entra people are refused.
- A person is never known by their email: always by the sign-in, its
  issuer and the stable ID it gives them.

## Groups

The groups come from the group claim. When the sign-in leaves them out
(Microsoft Entra does for people in more than about 200 groups) or the
token has no group claim, Mergepace treats the groups as **unknown**, never
as "in no group": no group grant applies until they are read another way
(reading them from Microsoft Graph comes in a later part).

## Keep people in sync

With **Keep people in sync**, your company tells Mergepace who works there and
which groups they are in (SCIM 2.0). It is off on every server until whoever
runs it sets `MERGEPACE_COMPANY_SYNC=1`, and then for every workspace until an
owner turns it on under **Members sign in with …**.

1. Press **Turn on**. Copy the key: it is shown only this once. **Replace the
   key** makes a new one and stops the old one at once.
2. At your company's sign-in, set up provisioning with the **Address** and the
   key (a bearer token).
3. Send each person's `externalId`: the ID their sign-in carries. Okta does
   that by itself. In Microsoft Entra, map `externalId` to `objectId`, and set
   your one tenant under **Allowed tenants**. Someone sent with another ID has
   no role from a group.

| Your company | Mergepace |
| --- | --- |
| Adds someone | They are known before their first sign-in |
| Changes someone's groups | Their role follows within a minute |
| Turns someone off, or removes them | Their sign-ins through the company and the agent apps signed in with it end within a minute, they can't sign in with it again, and the role given to them in this workspace is removed. A document connection they signed in for (such as Google Docs) stops at once when they have no role left |
| Turns them on again | Their groups' roles are back; a role given to them by name isn't |

- Mergepace never changes who has access on GitHub or GitLab. **People** says
  when someone who left still has it. It can tell only for someone who linked
  that account to their company sign-in.
- While it is on, groups come from your company's calls, not from sign-ins.
  Until it has sent a group, that group's role reaches nobody.
- People are matched by that ID only, never by a name or an email.
- It never makes or removes an Owner: an Owner keeps the role until another
  Owner removes it on People.
- A group's role stays when the group is renamed, and goes when it is removed.
- Mergepace keeps each person's ID, user name, shown name and groups, and
  whether they are on. Of someone removed it keeps the ID only. All of it goes
  when you turn sync off, or change or remove the company sign-in.
- Every change is in the workspace's audit log, by "company sync".

At most 20,000 people and 2,000 groups a workspace.

## When it doesn't work

Each message says what to do. The usual causes:

- "isn't set up completely": the sign-in address or client ID is missing;
  fill them in.
- "names another issuer": the sign-in address isn't the one your sign-in
  publishes; copy the issuer address from its settings.
- "Your company's tenant may not sign in" or "Your account's domain may
  not sign in": ask an Owner to allow it, or sign in with your own
  company's sign-in.
- "signed in without an ID token": the app isn't set up for OpenID Connect
  (it must allow the `openid` scope).
