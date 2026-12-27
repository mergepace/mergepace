# Email

Mergepace can email people what needs them. It is **off until whoever runs
the server sets it up**. It sends the alert emails below to one address you
choose, and each person can choose their own emails under **What reaches you** in Settings. This
page is for whoever runs the server.

## What the server needs

Two values in the server's environment, read once when Mergepace starts:

| Value | What it is |
| --- | --- |
| `MERGEPACE_SMTP_URL` | Your mail server, as `smtp://user:password@mail.example.com:587`. The user name and password are optional; the port is 587 when left out. |
| `MERGEPACE_EMAIL_FROM` | Optional. The address the mail comes from. When left out it is `mergepace@` followed by this server's host name. |

Restart Mergepace after changing either. With no `MERGEPACE_SMTP_URL`,
email stays off and nothing else changes; if the value can't be used,
Mergepace says what to fix.

## Each person's own emails

Once the mail server is set (above) and the server has its database, the
**Needs you** page of everyone signed in with GitHub has a card, **Email
me**, with three choices: **What needs me**, **A daily digest** and
**Nothing**. Nothing is picked until a person chooses.

- A person types their address once. Mergepace emails it a link and uses the
  address only after they open the link and press **Confirm**. The link works
  once, for a day, and only for the person who asked.
- To change the address, type the new one: emails keep going to the old one
  until the new one is confirmed.
- One person can ask for a link once a minute and 5 times a day, and one
  address gets links for at most 3 people a day.

**What needs me** sends what the Needs you page lists under needs you:
each thing once, a few minutes after it comes up, and several that come
close together in one email. What is over by then isn't sent.

**A daily digest** is one email in the person's morning (between 8 and noon
in the time zone their browser had when they saved): a line for each
repository they opened lately, with a link. A day when nothing happened
sends nothing.

Both leave out a repository the person can't open any more. One person gets
at most 20 emails a day; what comes after waits for the next day. A send
that fails is tried again a few minutes later. Every email says why the
person gets it and links to where they change or stop it.

## Alert emails

Each email's subject is the problem itself ("Mergepace: tests failing on main
in acme/app"); with several problems it says how many ("Mergepace: 3 things
need you"). The body says what happened, gives one link for each problem, and
ends with a line for whoever reads it: why they get the email and who to ask
to stop it.

When main stays broken or nothing lands, Mergepace emails one address you
choose, so a person hears about it without opening Mergepace:

- **Tests failing on main for over an hour** (and they haven't passed again
  since);
- **Nothing merged for two hours** while an agent pull request is open or a
  task is claimed. Not while the repository is paused or in away mode: a
  person chose that.
- **Work is stuck**, when stuck-work recovery told about it: what is stuck
  and what Mergepace did, once for each stuck thing. Mergepace waits 10
  minutes after the first one, so several that come close together arrive
  in one email. The helper's suggested cause isn't in the email: open
  Mergepace to see it, with the one button, on Today under Needs you.

To turn them on, set both, then restart Mergepace:

| Value | What it is |
| --- | --- |
| `MERGEPACE_SMTP_URL` | Your mail server (above). |
| `MERGEPACE_ALERT_EMAIL` | The one address the alerts go to, as `name@example.com`, for every repository on this server. A team list works well. |

They also need the database (`DATABASE_URL`): Mergepace saves each problem
it emailed there, so it is sent **once**, even after a restart or with
several server copies. A problem still going a week later is sent once
more. When several repositories have a problem at the same time, they come
in one email. A send that fails is tried again a few minutes later.

Mergepace looks for these problems in the repositories someone opened in
Mergepace in the last 30 days, every couple of minutes, from what it has
already read: it makes no extra calls to GitHub for them. If one value is
missing or can't be used, the server's log says what to set.

## Always encrypted

Mergepace sends only over STARTTLS and checks the server's certificate. If
your mail server doesn't offer STARTTLS, nothing is sent, and your password
is never sent in the clear. Each send has a time limit (30 seconds). A
server that keeps failing is left alone for a while before the next try.

The password is never logged, shown or put in an error message.

## What a message contains

One plain-text message per send, with a short subject and a few lines. It is
written only from Mergepace's own words, numbers and references: never the
text of an issue, pull request or comment, so nothing someone else wrote
reaches an inbox through Mergepace.
