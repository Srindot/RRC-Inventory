# RRC Inventory - Maintainer Runbook

For whoever looks after the server next. The lab has few maintainers and students move
on, so this is written to be followed without the person who wrote it. The
[README](../README.md) covers what the site does for users; this covers keeping it running.

---

## What runs where

Everything runs with Docker Compose on one machine (`docker-compose.yml`):

| Service | What it is |
|---|---|
| `db` | PostgreSQL 16. Not reachable from outside the machine. |
| `backend` | The Go API (`backend/`). Updates the database tables on every start. |
| `frontend` | The SvelteKit site (`frontend/`). |
| `caddy` | Reverse proxy on ports 80 and 443, in front of the other two (`Caddyfile`). |

Data lives in named volumes, which survive stops, reboots and rebuilds:

| Volume | Holds |
|---|---|
| `postgres_data` | Everything: users, loans, items, bookings, notifications, printer codes |
| `uploads_data` | Item photos |
| `caddy_data` | The HTTPS certificate authority (keep it, or every device must re-trust a new one) |
| `caddy_config` | Caddy's own state |

> **Warning:** never run `docker compose down -v` - it deletes the volumes. `./stop.sh` is safe.

Settings live in `.env` (copied from `.env.example`, never committed): database password,
first admin login, `SITE_HOST`, `ALLOWED_ORIGINS`, `PRINTERS`, `TZ`. The site is only
reachable on the IIIT network (wifi@iiith or OpenVPN).

Keep `.env` private: `chmod 600 .env`. It holds the printer access codes, and anyone
on the server who can read it can drive the printers directly, bypassing the site and
its action log. `./setup.sh` sets this, and `./restart.sh` and `./backup.sh` warn if
it has been loosened.

---

## First install

1. Install Docker and Docker Compose. Add the user that will run the system to the
   `docker` group.
2. `git clone` the repo and `cd` into it.
3. `cp .env.example .env` and set at least `POSTGRES_PASSWORD`, `ADMIN_USERNAME`,
   `ADMIN_PASSWORD`, `SITE_HOST` and `ALLOWED_ORIGINS` (see the README).
4. `./setup.sh` (builds the images), then `./start.sh`.
5. Open `http://<server-ip>/login` and log in with `ADMIN_USERNAME` in the email field.
   If you left `ADMIN_PASSWORD` empty, the generated password is in `./logs.sh`.
6. Change that password (**Account** page), then make a second Server Admin (below).
7. Set up the nightly backup cron job: `./setup.sh` offers to, or see the README,
   "Automatic daily backups".

Moving to a new machine: do steps 1-2, extract `.env` from a backup archive
(`tar -xzf <archive> ./env && mv env .env`), do steps 4-5, then `./restore.sh <archive>`.
The restore also brings back the HTTPS certificate authority. Caddy keeps serving the
certificate it already issued from the new machine's own CA until that renews (up to
about a day), so trusted devices may warn until then. To switch straight away:
`docker-compose exec caddy rm -rf /data/caddy/certificates/local && ./restart.sh`.

---

## Upgrading

```bash
./backup.sh            # always first - this is your undo
git pull
./restart.sh --build   # rebuild and start the new version
./logs.sh              # watch the backend start cleanly
```

`./restart.sh` without `--build` restarts the old images and does not pick up new code.
If the new version misbehaves, `git checkout` the previous commit, `./restart.sh --build`,
and `./restore.sh` the backup you just made.

**Upgrading from the version without accounts:** on first start the old admin logins
become accounts (they type their old username in the email field, same password):
former super admins become Server Admins, other admins go into a "Lab Admin" group
without user management, and existing mocap bookings move onto the Motion Capture Lab calendar.
Everyone else signs up fresh at `/register`.

---

## Day-to-day tasks

Most of this is on the **Admin** page (the Admin link appears once you log in with
management access); threads are on the **Threads** page. Users only see the tabs their
permissions allow.

### Check what needs doing
Open **Dashboard**. **Needs you** lists only things you can act on (sign-ups, approvals,
thread access requests, overdue loans, reported problems, unconfirmed tracked items, fewer
than two Server Admins), each linking to where you deal with it. An empty list means
nothing is waiting. There is nothing to set up.

### Approve a sign-up
Lab Admins and Server Admins can do this. **Admin → Sign-ups**: check the person is in the lab
and the group they picked (Student, Intern or Prof; change it in the dropdown if wrong), then
**Approve**. **Reject** disables the account. To make someone a Lab Admin or Server Admin, approve
them first, then a Server Admin changes their group under **Users & groups** (below).

### Reset a forgotten password
There is no email. **Admin → Users & groups → Everyone → Reset password** on their row, type a
temporary password (8+ characters), tell them in person, and ask them to change it on their
**Account** page. Resetting logs them out everywhere.

### Make someone a Lab Admin

Lab Admins are the designated people who sign off on robot bookings, threads' robot access
and loans, and look after the hardware (inventory, printers, robots). **Admin → Users & groups → Everyone**: set their
group dropdown to **Lab Admin**. Profs don't sign off; give an individual the approve
permissions under **Access** only if you really mean it.

### Make someone a Server Admin
**Admin → Users & groups → Everyone**: set their group dropdown to **Server Admin**. You cannot
change your own account, so another admin has to change yours.

> **Keep at least two Server Admins at all times.** If the only one leaves, nobody can
> manage users or reset passwords. Before you hand over, make your successor a Server
> Admin and check they can log in.

### Locked out: no Server Admin can log in
On the server, in the repository folder, give an existing account a new password and make
it an active Server Admin:

```bash
docker-compose exec backend /app/main reset-admin <email or username>
```

It prints a temporary password and logs that account out everywhere; nothing else changes
and the site keeps running. Log in with it and change the password on the **Account** page.
Use `docker compose` instead of `docker-compose` if that is what the server has.

### Change what a group can do, or give one person extra access
- Whole group: **Admin → Users & groups → Groups** grid, tick or untick.
- One person: **Access** on their row, then grant or revoke individual permissions.

Defaults: Student and Intern borrow, book mocap and mech, and send prints. Prof adds *own
bookings and loans need no sign-off* and *create research threads*, but does not sign off
for others. Lab Admin adds approving robot bookings and loans and managing inventory,
printers and bookings. Server Admin has everything.

### Set up a robot
**Admin → Bookings → Robots and labs → + Add robot**:
- **Name** (e.g. "UR5 #1") and **Id** (e.g. `ur5-1`, lowercase; it cannot be changed later).
- **Lab**: Mech Lab or Mocap Lab.
- **Only research threads with access can book it** - tick this for robots booked by
  thread. Also **Every booking needs a lab admin's approval** and **Bookable**.
- **Longest booking** in hours (0 = 12) and **Upcoming bookings per person** (0 = no limit).

To retire a robot, **Edit** it and untick **Bookable**.

### Create a thread and add members
A prof (or anyone with *create research threads*): **Threads** page → create the thread
with a name and description. You are its lead. Add or remove members on the thread card,
then ask for access to the robots it needs; a lab admin gets a notification.

### Sign off a thread's robot access, set weekly hours, or withdraw it
Lab Admins (*approve robot bookings*): **Threads** page → **Waiting for your sign-off**.
Approve with a weekly allowance in hours (0 = no limit), or decline (the request just
disappears). To change the hours or withdraw access later, use the thread's card. Withdrawing
stops new bookings; bookings already made stay, and requests still waiting can no longer be
approved. The allowance counts the thread's approved hours and its still-approvable requests on
that robot in the Monday-Sunday week; Lab Admins can book over it. Lab
Admins can also edit or deactivate any thread there.

### Unblock someone
A person cannot borrow or book while either is true:
- **A loan 7+ days overdue.** Best: they answer the notice on their **Account** page (still
  using / returned / lost). "Still using it" works three times per loan; after that, or if
  they can't answer: **Admin →** the lab's tab → that loan → **Extend**, or **Can't Find
  This Item** if it is really gone. If it turns up later, **Mark as found** closes the loan.
- **Two no-shows in 30 days.** If a report was wrong, someone with *manage bookings*
  opens that booking on the calendar and clicks **Clear no-show**. Otherwise it lifts by
  itself once the older no-show is 30 days old.

### Merge duplicate items
**Admin → Items**: on the duplicate's row pick the real item in **Merge into…**, then click
**Merge into**. Its loans move to the real item and the duplicate is deleted. Its name keeps
pointing at the real item, so nobody recreates it by typing the old name. The real item
takes over any rules, custodian and counted quantity it didn't have.

### Move a loan to someone else
When gear changes hands without coming back, the new holder clicks **I have this now** and
the old holder confirms on their **Account** page. If the old holder can't (they've left,
say), anyone with *manage inventory* can do it: **I have this now** on the loan moves it
straight to their account, then hand it on the same way.

### Mark an item tracked (or lab only / needs approval)
**Admin → Items → Edit** on its row: tick **Tracked**, pick a **Custodian**, **Save**. The
custodian then gets a monthly "is it where the system says?" check. **Lab only** and
**Borrowing needs approval** are on the same form.

### Book for someone
Anyone with *manage bookings* sees extra name/phone fields when booking, for people who
ask in person. Thread membership, per-person limits and the no-show pause do not apply to
these bookings, but a robot that only threads can book still needs a thread with access.

---

## Backups and restore

Commands and details are in the README ("Data, backups and portability"). In short:

- `./backup.sh` - one archive in `backups/` with the database, photos, `.env` and the
  HTTPS certificate authority.
- `./backup.sh --cron` nightly via crontab, keeps 14.
- `./restore.sh backups/<archive>` - saves a safety copy first, then restores; puts the
  archive's `.env` in `backups/env-from-<archive>` to compare, never over the live one.
- **Archives hold secrets** (database password, printer access codes, the CA key). Keep
  them private, and **copy one off this machine every week or so** - the backups share
  a disk and a home directory with the site, so a dead disk or a removed account takes
  both. Check `backups/backup.log` is empty.

### Printer problems

- **Who did that?** Admin → Printers → *Printer actions* lists every start, stop, pause,
  resume, upload, file delete and access-code change made from the site, with the person.
- **A printer shows offline and the log says "presented a certificate for ..., not
  printer ..."**: the IP address in `PRINTERS` now belongs to a different device (or the
  serial is wrong). Find the printer's real IP (`tools/printer_discover.py`), fix
  `PRINTERS`, `./restart.sh`.
- **Access code changed**: paste the new code into the printer's card. If you fix it in
  `PRINTERS` instead, that wins on the next restart over any code saved from the page.
  One exception: a code saved from the page before the November 2026 update keeps
  winning after that update, until `PRINTERS` next changes. If a printer then shows an
  access-code problem while `PRINTERS` is right, paste the right code into its card.
- **Renaming a printer** in `PRINTERS` changes its id; its print log and saved code stay
  under the old name.

---

## Running the tests

```bash
cd backend && go test ./...
```

Most tests need no database. Some printer tests start fake printers on `127.0.0.1`, so they
fail in sandboxes that forbid opening local ports - that is the environment, not the code.
Tests that do need Postgres skip themselves unless `TEST_DATABASE_URL` points at a scratch
database (they empty the tables they use - never point it at the live one):

```bash
docker run -d --rm --name scratch-db -p 55432:5432 -e POSTGRES_PASSWORD=p postgres:16-alpine
TEST_DATABASE_URL='postgresql://postgres:p@localhost:55432/postgres?sslmode=disable' go test ./...
docker stop scratch-db
```

Run the tests before deploying any backend change. Base images in the Dockerfiles and
`docker-compose.yml` are pinned to exact versions; bump them on purpose and test.

---

## Where the code lives

**Backend** (`backend/`, Go + Gin + GORM):

| File | What's in it |
|---|---|
| `main.go` | Start-up, database migration, the router (every route is registered here or from the files below), loans and admin routes |
| `accounts.go` | Users, groups, permissions, sessions (stored in the database, 14 days), sign-up and login |
| `bookings.go` | Robots/labs ("resources"), bookings, approvals, no-shows, notifications |
| `threads.go` | Research threads, members, robot access and weekly allowances |
| `dashboard.go` | The Dashboard: needs you, my threads, lab usage |
| `inventory.go` | Item catalogue, borrowing, returns, hand-over, overdue answers, hourly reminders, merge |
| `printers*.go`, `printer_*.go` | Bambu printer status, camera, file upload, start/stop, print log, action log |
| `*_test.go` | Tests |

**Frontend** (`frontend/src/`, SvelteKit):

| Path | What's in it |
|---|---|
| `routes/+page.svelte` | Home page: borrow and return |
| `routes/items/` | What's in the lab |
| `routes/mocap/`, `routes/mechlab/` | Booking pages (both use `lib/BookingPage.svelte`) |
| `routes/account/` | My loans, bookings, overdue answers, password |
| `routes/threads/` | Research threads |
| `routes/dashboard/` | Dashboard |
| `routes/login/`, `routes/register/` | Log in and sign up |
| `routes/admin/` | The Admin page (tabs open directly with `/admin?tab=users`, `items`, `missing`, `bookings`, `printers`, `history`) |
| `routes/printers/` | 3D printers |
| `lib/auth.js` | Login state and API calls with the session token |
| `lib/BookingPage.svelte` | The calendar shared by both labs |
| `lib/NotificationBell.svelte` | The bell |

Permission names used in code: `borrow_items`, `book_mocap`, `book_mech`,
`approve_mech_bookings`, `approve_loans`, `auto_approve`, `create_threads`, `upload_prints`,
`manage_inventory`, `manage_printers`, `manage_bookings`, `manage_users`. The server enforces
all of them; the frontend only hides buttons.
