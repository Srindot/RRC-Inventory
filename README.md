<p align="center">
  <img src="rrc_logo.png" alt="Robotics Research Centre" width="160">
</p>

# RRC Inventory

The lab management site for the Robotics Research Centre, IIIT Hyderabad. It
tracks equipment loans, books the Motion Capture Lab and Mech Lab robots, runs
research threads, and shows and controls the lab's 3D printers.

It is a SvelteKit frontend and a Go (Gin) API over PostgreSQL, served by Caddy
and run with Docker Compose.

![Screenshot](preview.png)

The site is hosted on a lab server and is only reachable from the IIIT network
(wifi@iiith, or OpenVPN from outside).

## Contents

- [Quick start](#quick-start)
- [Accounts and access](#accounts-and-access)
- [Features](#features)
- [3D printers](#3d-printers)
- [HTTPS](#https)
- [Data and backups](#data-and-backups)
- [Upgrading](#upgrading)
- [Management commands](#management-commands)

Maintainers taking over the server should read [docs/RUNBOOK.md](docs/RUNBOOK.md).
UI conventions are in [docs/STYLE.md](docs/STYLE.md) (wording, shared
components, how to add a feature) and [docs/DESIGN.md](docs/DESIGN.md) (look).

## Quick start

Requires Docker and Docker Compose.

1. Copy `.env.example` to `.env` and set at least `POSTGRES_PASSWORD`,
   `ADMIN_USERNAME` and `ADMIN_PASSWORD`. Never commit `.env`.
2. Run first-time setup, which builds the images:
   ```bash
   ./setup.sh
   ```
3. Start the site:
   ```bash
   ./start.sh
   ```
4. Open `http://localhost`, or `http://<server-ip>` from another machine.

The first Server Admin account is created once, on an empty database, from
`ADMIN_USERNAME` and `ADMIN_PASSWORD`; log in by typing the username in the
email field. If `ADMIN_PASSWORD` is empty, a random password is generated and
printed in the backend logs (`./logs.sh`).

Stop the site with `./stop.sh`.

## Accounts and access

Everyone signs up at `/register` with their name, email, phone and whether they
are a student, intern or prof. New accounts stay pending until a Lab Admin or
Server Admin approves them under **Admin → Sign-ups**. Both are notified of
each sign-up, and pending sign-ups also appear under **Needs you** on their
dashboard. Approving can only put someone in Student, Intern or Prof; moving
people into Lab Admin or Server Admin is done by a Server Admin.

Every account belongs to one group, and the group sets its default access:

| Group | Default access |
|---|---|
| Student, Intern | Borrow equipment, book the mocap lab and Mech Lab robots, send prints |
| Prof | As above; their own bookings and loans need no sign-off, and they can create research threads |
| Lab Admin | As Prof, plus approve sign-ups, sign off robot bookings, thread robot access and loans, and manage inventory, printers and bookings |
| Server Admin | Everything, including managing users, groups and permissions |

Nobody can choose Lab Admin or Server Admin when signing up; a Server Admin
moves people into those groups. Accounts that sign up as Prof are checked on
approval. Server Admins can change each group's defaults in the **Groups** grid
and grant or revoke individual permissions for one person under **Access**.
There is no email, so Server Admins also reset forgotten passwords from the
users list.

Keep at least two Server Admins so the lab is never locked out.

Admin accounts from before accounts existed were carried over on first start
and keep their username and password. Former super admins became Server
Admins; other former admins became Lab Admins.

## Features

### Borrowing equipment

Borrowing works with or without an account. With one, you pick only the item
and the return day; without one, you also give your name and a 10-digit phone
number, return the item with that phone, and an overdue loan on that phone
pauses further borrowing. Borrows without an account are rate limited per
network, and items that need approval need an account. Pick an item, or type its name: a name the system has
not seen before is added to the catalogue, so the catalogue grows as people
borrow. Because a new name could be a training-gated item under another name
("Hot air station (blue)"), borrowing something new sends a request that a
staff member with *approve loans* checks first (inventory managers' own
borrows go straight through), and it needs an account. Names match regardless of case, spaces and punctuation ("RealSense
D435i" and "realsense-d435i" are the same item). A loan is an item, a quantity
and a return day. Current loans appear at the top of the home page with an
**I've returned it** button. A request for an item that needs approval can be
withdrawn from the **Account** page until it is decided. The same rules
(status, training, consumables) are checked when borrowing, on both steps of a
hand-over (against the person taking it over) and when a request is approved:
retired and out-of-service items can't go out, and items needing repair warn. Loans made without an
account are returned with the phone number they were made with.

**What's in the lab** (`/items`) lists every item and who has it. If someone
hands you an item directly, **I have this now** moves it to your account; with
several on one loan you say how many, and they keep the rest. The person who
had it is asked to confirm on their **Account** page first (a phone number is
no proof among lab-mates); inventory managers can move a loan directly. Anyone
can report a problem with an item, and clear it once fixed.

Inventory managers can set rules per item:

- **Lab only**: a warning that the item should stay in the lab.
- **Needs approval**: the loan waits for someone with *approve loans*.
- **Tracked**: for valuable equipment. Borrowers confirm they take
  responsibility, and the item's custodian is asked monthly to confirm it is
  where the system says. Answering "can't find it" tells the inventory
  managers once per check.

Merging a duplicate into another item keeps the duplicate's name as an alias,
so typing it again finds the real item instead of recreating the duplicate. The
real item takes over any rules (training included), custodian, photo and
location it lacked, the counted quantity (stock, for consumables), the worse of
the two conditions, and the duplicate's documents and maintenance records; the
duplicate's asset tag keeps opening it. Only items of the same kind merge.

**Overdue loans.** Borrowers are reminded the day before an item is due, once
it is overdue, and again every week while it stays overdue. They answer on
their **Account** page: still using it (extends by seven days, at most three
times; after that an inventory manager has to extend it), returned, or lost. A
loan seven or more days overdue pauses that person's borrowing and booking
until they answer. A missing item that turns up is marked found, which closes
the loan.

### Inventory catalogue

**Inventory** (`/items`) is the catalogue: search by name, asset tag, serial
number or category, and filter by category, location, status (working, needs
repair, out of service, retired) and kind (equipment or consumable). Every
item has its own page, `/items/42` or `/items/RRC-0042`, with its photo,
details, location, who has it, documents (manuals and datasheets) and its full
history. Quick jump and QR scans open it. Other features add cards to that
page through `frontend/src/lib/items/sections.js`.

Every item gets an **asset tag** (RRC-0001 upwards). Staff with *manage
inventory* can type a different one to match a label already on the item
(RRC-142 becomes RRC-0142; other short labels such as MECH-17 are kept); a
tag is never used twice, not even after its item is deleted or retagged: an
old tag keeps opening its item. RRC numbers go up to RRC-999999, and a typed
tag can't contain "/". They can also:

- add, edit and **retire** items (with photo, manufacturer, model and serial
  numbers, purchase cost and date, funding source, and for consumables the
  unit, starting stock and reorder level);
- keep the **locations** tree (`/locations`): labs hold rooms, rooms shelves,
  shelves bins. Rename and move places, delete them once empty, and move
  items between them. Moves are logged in each item's history;
- attach **documents**: PDFs or pictures up to 10MB (checked by their
  content, not their name) or links. Files start *staff only* (invoices,
  quotes) and can be opened up to everyone logged in; opening any file needs
  an account. Purchase cost, date and funding, serial numbers, notes and what
  an edit changed are shown only to inventory staff (cost, date and funding
  also to purchase approvers);
- **print labels** (`/labels`): an A4 sheet of QR stickers (24, 14 or 40 per
  sheet) for chosen items, a location, or everything not printed yet. Print
  at actual size with no margins. Labels encode `SITE_URL` (set it in `.env`
  to the address phones reach the site on); without it, the page's own
  address, with a warning if that looks like localhost or plain http. Each item page prints its own label too;
- **import and export** a CSV (`/items/import`). Choosing a file runs a dry
  run: columns are matched to fields (change any that are wrong) and each row
  says whether it adds an item, updates one, changes nothing or has an error.
  Rows find their item by asset tag, then by name; empty cells change nothing;
  locations are paths ("Main Lab > Room 2 > Shelf B") and are created when
  missing (a new top-level place is a room unless it names a lab, so a
  spreadsheet never adds labs to Who's In). Changing the columns doesn't re-run
  the dry run until you press **Check again**. Files can have up to 2000 rows.
  Importing then applies every row in one go, or nothing if any row
  has an error (unless you choose to skip those rows). A template and an
  export in the same columns are on the same page.

**Scan a Tag** (`/scan`) reads a label with the camera, or takes a typed tag
(142 is enough for RRC-0142), and offers to borrow, return or open the item.
Labels encode `https://<site>/scan?tag=RRC-0142`, so a phone's own camera app
opens the item too. The in-site camera needs HTTPS (see [HTTPS](#https));
typing a tag always works.

Retired and out-of-service items can't be borrowed; for an item that needs
repair the borrow form warns first. The borrow form searches the catalogue by
name or tag, and an item's page or a scan opens it with the item chosen. The
rule lives in `borrowCheck` (`backend/catalogue_borrow.go`).

### Booking the Motion Capture Lab and Mech Lab robots

`/mocap` and `/mechlab` show a week calendar for the mocap lab and for each
robot. Anyone can view them; booking needs an account. Click an empty slot to
book and cancel your own bookings from the calendar. Booking managers can book
on someone else's behalf.

Each robot can have its own rules, set under **Admin → Bookings → Robots and
labs**:

- **Research threads only**: the booking is made for one of your research
  threads, and only if that thread has access to the robot.
- **Needs approval**: the booking stays pending until someone with *approve
  robot bookings* approves it. Approving one request declines the others for
  the same slot, and so does a booking that needs no approval (a prof's, or one
  made on someone's behalf). If the approved booking is later cancelled, the
  people it beat are told the slot is free again. Approval is refused if the
  requester has since been paused, or their thread has lost access. A request
  not approved before its start time lapses: it no longer counts toward any
  limit or allowance, leaves the calendar, and its owner can remove it.
- **Limits**: the longest single booking (12 hours by default) and the number
  of upcoming bookings one person may hold.

Bookings can run past midnight: an end time before the start time means the
next day, within the robot's longest booking.

**No-shows.** From 15 minutes after a booking starts, someone else with a
booking on that robot that day (made before the missed one started), or a
booking manager, can report a no-show. Two
no-shows in 30 days pause that person's booking until the older one is 30 days
old. Booking managers can clear a no-show reported by mistake.

### Research threads

A research thread (`/threads`) is a project, and threads decide who can book
which robot.

- A prof creates the thread, becomes its lead, and manages its members.
- The lead requests access to a robot. A lab admin approves it, optionally with
  a weekly allowance in hours, and can change the allowance or withdraw access
  later. A lab admin's own request is approved immediately.
- Members book that robot for the thread, and the booking is labelled with the
  thread's name. The allowance counts the thread's approved hours and its
  requests that can still be approved, in the Monday-to-Sunday week of the
  booking; lab admins can exceed it.
- Withdrawing access stops new bookings; existing bookings stay.

Lab admins can edit or deactivate any thread.

### Consumables

Consumables (screws, tape, filament) are taken, not borrowed: `/consumables`
lists each one with its stock level, unit, location and reorder level, marked
in stock, low or out.

- Anyone who can borrow takes some, optionally for one of their research
  threads and with a purpose. Consumables can't go through the borrow form.
  Taking follows the borrowing rules: not while a loan is a week overdue,
  not from a retired or out-of-service item, and not without the training
  the item needs (inventory managers are not held back).
- Add a consumable on `/items` (kind Consumable, with a unit, a location and
  a reorder level); its stock is then managed here.
- Inventory managers restock (with an optional cost and note), write stock off
  with a reason, or set the level to what they counted.
- Every change is saved atomically, can never take the level below zero, and
  is recorded in the item's history with who made it.
- When an item drops to or below its reorder level, inventory managers get one
  notification. They are told again only after it has been restocked above the
  level and runs low again. A reorder level of 0 turns alerts off.
- **Needs reordering** (inventory managers) lists the low items with a
  suggested quantity (back to twice the reorder level), and downloads as CSV.

### Stock-takes

Inventory managers count a location, including everything inside it, at
`/stocktake`. The page lists what should be there; scan labels with the camera
(or type the tags), tick items off and enter counts for consumables. Items
out on loan are not expected on the shelf, and anything scanned that belongs
elsewhere is shown as such. Progress is saved as you go, so a stock-take can
be carried on from another device. Finishing shows a summary and applies it
once: counts become stock levels (plus anything taken, restocked or written
off since the count), chosen items found here are moved here, and chosen
equipment not found is marked missing. Something borrowed while the count
was going on is "on loan", never missing, and equipment found again loses the
issue an earlier stock-take left on it. Two stock-takes that cover the same
places (a room and one of its shelves) can't be open at once. Past
stock-takes and what happened to each item stay listed. Locations are set up
at `/locations`.

### Dashboard

`/dashboard` is available to everyone logged in, next to Home in the menu.

- **Needs you** lists only things the viewer can act on: their overdue loans,
  tracked items they look after, bookings, loans and thread access waiting for
  sign-off, overdue loans across the lab, items with a reported problem,
  tracked items not confirmed in a month, pending sign-ups, and a warning if
  there are fewer than two Server Admins.
- **My research threads** shows members, robot hours used against this week's
  allowance, upcoming bookings and the equipment members hold.
- **Lab usage** (Lab and Server Admins) shows robot and thread hours over the
  last four weeks, the most borrowed items over 90 days, and no-shows.

### Maintenance

`/maintenance` is for staff with **Manage maintenance** (Lab Admins by
default).

- **Equipment status**: an item is working, needs repair, out of service or
  retired. Changing it needs a reason and goes in the item's history. A
  problem someone reported can be turned into "needs repair" in one click.
- **Maintenance records**: repairs, servicing, calibration and inspections,
  with the date, who did it, the cost and notes. Logging a repair can put a
  broken item back to working (and clears its reported problem). Deleting a
  record logged against a schedule puts the schedule's dates back.
- **Schedules**: recurring tasks such as "calibrate every 6 months" (monthly
  from 31 Jan is due 28 Feb). Logging the work against a schedule moves its
  next due date on. When a task falls due, everyone with Manage maintenance
  is told, and so is the item's custodian (with a link to the item) while
  their account is active; it is repeated weekly while overdue. Schedules of
  deleted items or removed printers send nothing and can be deleted from the
  overview.
- The 3D printers get records and schedules too, on the same page.
- Each item's page has the same maintenance card for these staff.

### Training

`/training` shows everyone their own training records: current, expiring
soon, expired or not done, and what each training is needed for. A record
"valid until 8 Dec" counts through the whole of 8 Dec. People are reminded
14 days before a training expires; bookings they hold after that day for
something that needs it are named, and the booking managers are told.

Staff with **Manage training** add trainings (valid for some months, or for
good), record completions for many people at once, revoke someone's
training (every record they hold for it), see who is expiring and export the
records as CSV. Revoking lists the person's upcoming bookings that need the
training for the booking managers. They also choose what needs a training,
and the server enforces it with a message naming the training:

- booking the MoCap Lab or a Mech Lab robot (checked again when a request is
  approved),
- sending a 3D print from this site (one training for all printing; starting
  a print on the printer's own screen is not checked, and printer admins, who
  start prints from the site, don't need it),
- borrowing or taking an item (set on the item's page, where everyone sees
  it; inventory managers can set it too).

Staff who run the area (Manage bookings, Manage printers, Manage inventory)
and training managers are not held back. Without an account you can't borrow
an item or send a print that needs a training.

### Purchase requests

`/purchases` is for anyone with *Request purchases* (students by default).

- A request lists one or more things to buy (description, link, vendor,
  quantity, estimated cost each), why, an optional research thread you are a
  member of, the funding source or grant, and how urgent it is. Save it as a
  draft or send it for approval; you can withdraw it until it is decided.
  Drafts are yours alone until you send them. One person can make up to 20
  requests a day.
- Profs and Lab Admins (*Approve purchases*) approve or decline it (declining needs a
  reason), mark it ordered (order reference, vendor, actual cost), record what
  arrives (part of a line at a time is fine) and close it. Every step is
  recorded with who did it and when; the requester is notified of each one and
  approvers of each new request. Nobody approves their own request unless they
  are the only approver.
- An approver can cancel an approved or ordered request, with a reason (the
  requester is told). Cancelled requests don't count towards spending.
- The actual cost is the order total typed in when it is ordered. Without
  one, it is added up from the actual cost each entered when things arrive
  (quantity received × actual cost each).
- When something arrives: a line linked to a consumable raises its stock and
  logs a restock on the item; a line linked to pooled equipment (a total
  quantity above 1) raises that total; a line for new equipment, or more of
  per-unit equipment, adds one item per unit (each with its own asset tag,
  at most 100 a line and 200 new items a receipt); a line for a new
  consumable adds one stocked item. Cost, purchase date and funding source
  are filled in. Names stay unique so every item can be edited: units bought
  together are named after their tags, "Oscilloscope (RRC-0153)".
- A linked item that was merged into another is followed to it; one deleted
  since is made again from the line.
- Staff see all requests with filters (status, thread, funding source), a CSV
  export, and spending per research thread and per funding source.

### Announcements

`/announcements` lists current and past announcements for everyone logged in.
Staff with *Post announcements* post them with a title, plain text, a level
(info, warning, urgent), an optional lab, start and end times, and a pin.

- While it runs, an announcement is a banner at the top of every page. Each
  person can close it (remembered on their account), except an urgent one,
  which stays until it ends.
- When it starts, everyone with an active account gets a notification, and an
  email if email is set up (below).

Email is optional and used only for announcements. Set `SMTP_HOST`,
`SMTP_PORT` (default 587), `SMTP_USER`, `SMTP_PASS` and `SMTP_FROM` (an
address, or `RRC Lab <rrc-lab@example.org>`) in `.env`. Mail is always
encrypted: STARTTLS, or TLS from the start on port 465 (`SMTP_TLS=implicit`
or `starttls` overrides the guess). Without `SMTP_HOST` nothing is emailed.

Each email waits in an outbox table until it is sent, so a restart doesn't
lose the rest of a batch. The background loop sends them over one
connection, one a second. If the mail server can't be reached three times in
a row it stops and tries again after 1 minute, then 2, 4 … up to an hour. A
message refused for good is given up; one cut off mid-send by a restart is
not sent again, because it may already have been delivered.

### Who's In

`/presence` shows who is in each lab. Anyone with *Sign in and out of the lab*
signs in to a lab on arrival and out on leaving; signing in elsewhere signs
you out of the first lab.

- Who is in each lab, and how many, needs an account; logged-out visitors are
  asked to log in. Staff (manage users, manage inventory or view reports) also see
  after-hours buddies and personal emergency contacts, can sign someone out,
  and get the after-hours list and the history (who was in a lab at a given
  time, with CSV export).
- Signing in after hours (`PRESENCE_AFTER_HOURS`, default `22:00-07:00`)
  needs the name of the person with you or "I'm working alone". It is recorded
  and shown on the after-hours list; nobody is notified.
- Anyone who forgets is signed out after `PRESENCE_MAX_HOURS` (default 14),
  or at `PRESENCE_SIGN_OUT_AT` (e.g. `23:59`) if set, marked as automatic.
  The fixed time doesn't apply to sessions started after hours; they get
  only the maximum stay. One person can sign in up to 30 times an hour.
- Staff print a QR code for each lab door (Door QR Codes tab); scanning it
  opens a one-tap sign in or out for that lab.
- The emergency contact list on the page is kept by staff. Everyone can add
  their own emergency contact on Your Account; only staff see it.

The labs are the top-level lab locations in the inventory, or Main Lab, Mech
Lab, MoCap Lab and Control Lab until those exist.

### Notifications

The only email is announcements (above). Sign-ups, access requests, approvals, hand-over requests,
overdue reminders, no-show reports, monthly checks and finished or failed
prints all appear under the notification bell in the site header. The bell
checks for new ones every minute while the page is open, and marks read only
the ones it showed. Read notifications are deleted after 90 days.

### Reports

**Reports** (`/reports`, needs *view reports*) adds up usage for a date range
(last 30 days, last 90 days, this year, or custom dates): loans (started,
returned, out now, overdue now, most borrowed, per lab), booked hours and
no-shows per resource, 3D print jobs and hours per printer, paper jobs and
sheets with the top users, purchase spending by thread and funding source,
consumables taken and running low, and lab sessions with person-hours and
after-hours visits. Each card has a **Download CSV** button
(`GET /api/reports.csv?section=loans|bookings|printing|paper|spending|consumables|presence&from=&to=`);
the whole report is `GET /api/reports?from=YYYY-MM-DD&to=YYYY-MM-DD`
(default: the last 90 days).

## 3D printers

The **3D Printers** page shows live status for the lab's Bambu Lab P1S
printers: whether each is idle or printing, progress, time remaining,
temperatures, AMS filament and a camera view (about one frame every two
seconds, the fastest the P1S allows over the local network). Anyone on the lab
network can see the status, the camera, the file names and each printer's file
list, and can send a sliced file (without an account: at most 10 files per 15
minutes per network). The controls (light, pause, resume, stop, start, delete)
need an account with printer admin rights. Who sent a print is shown only to
people who are logged in. A printer takes one file at a time and refuses new
ones from non-admins once it holds 500 files; logged-in users may replace a
file of the same name that they sent themselves.
The page stops polling while its tab is hidden.

**AMS filament.** Each AMS slot shows material, colour, remaining amount and
which slot is feeding, plus the unit's humidity and temperature. This comes
from the spool's RFID tag: genuine Bambu spools identify themselves, while
third-party filament shows whatever was set on the printer screen, with the
amount shown as unknown.

**Sending files.** Users with *send files to printers* (every group by default)
can drag a sliced `.3mf` or `.gcode` onto a printer's card. The file is copied
to the printer's storage, so nobody has to switch to the printer network to
send it from Bambu Studio. A name already on the printer is refused before the
file is uploaded, and two people sending the same name at once cannot
overwrite each other.

**Whose print is it.** A file sent through the site is recorded as yours: the
printer card shows "sent by" while it prints, the print log has a *Sent by*
column, and you are notified when it finishes, fails or is stopped. For files
sent from Bambu Studio or a card the site cannot know, so start those names
with your own (`srinath_bracket.3mf`).

**Control.** Starting, pausing, resuming and stopping prints, the chamber light,
and deleting files from a printer need *control printers* access (Lab Admins
and Server Admins by default). When starting a sliced `.3mf` with the AMS, the dialog reads the file and
lists each filament the plate uses (colour, type, grams), each with its own AMS
slot. It starts with the best match by material and colour. Start is blocked
while a used filament has no slot, or its slot is empty. Prints can be started
from the site: the start
dialog shows the latest camera picture and will not send the job until you tick
that the plate is clear, because a P1S cannot tell and a printer showing
*Finished* usually still has the last part on it.

**Print log.** Every print is recorded from the printers' own state: start,
end, result, and who stopped it. A print cancelled on the printer's screen or
in the Bambu app is recorded as stopped, not failed, and only genuine failures
alert the printer admins. Restarting the site mid-print picks the job up again;
a print that ended while the site was down is closed with its real result, or
marked *interrupted* if that cannot be known.

**Printer actions.** Admin → Printers lists who started, stopped, paused,
resumed, sent or deleted what, and who changed an access code, with the time.
This is kept in the database, so it survives restarts and log rotation.

### Configuration

List the printers in `.env`:

```
PRINTERS=Name|host|serial|accesscode,Name2|host2|serial2|accesscode2
```

Enable **LAN Only Mode** on each printer and read the access code from its
screen. On firmware 01.10 and later also turn on **Developer Mode** (Settings →
LAN Only Mode on the printer screen). Without it the printer refuses every
command from the site (start, pause, stop, light) and raises HMS
`0500_0500_0001_0007`, "MQTT command verification failed". The site then shows
that error instead of claiming the command worked. Status, camera and file
transfers work either way. `tools/printer_discover.py` prints the name, IP and serial of every
printer on the network. If `PRINTERS` is unset, the printer page is hidden. The
server must be able to reach the printers' network. Access codes are
credentials: keep them in `.env`, never in the repository.

A printer's id comes from its name, so renaming a printer in `PRINTERS` gives
it a new id: its print log, saved access code and upload history stay with the
old name. Two names that reduce to the same id (`Printer 1` and `printer-1`)
are refused; the second is skipped with a message in the logs.

The site checks each printer's certificate names the serial in `PRINTERS`
before sending it the access code, so a wrong IP address shows the printer as
offline (with the reason in `./logs.sh backend`) rather than handing the code to
whatever device answers there.

If a printer's access code changes (toggling LAN mode regenerates it), its card
shows an **Access code changed** warning and an admin can paste the new code
into the page. The printer reconnects without a restart, and the new code is
stored in the database, overriding `PRINTERS` - until someone edits that
printer's code in `PRINTERS`, which then wins on the next restart.

## Paper printer

The **Paper printer** page sends documents to the lab's Brother DCP-T730DW.
It needs an account: logged-out visitors are asked to log in, and every
`/api/paper` call answers 401 without one. Drop a PDF, PNG or JPEG (up to 25
MB) and a print dialog opens: a large preview of each sheet on the left (with
"Sheet 3 of 12" arrows and thumbnails) and the settings on the right. The
settings offer only what the printer reports it supports: copies and collate,
pages (all, odd, even or a range, optionally reversed), orientation, paper
size and type, two-sided (long or short edge), colour, quality (draft, normal,
high), pages per sheet (1, 2, 4, 6, 9 or 16, with order and borders), scale
(fit, actual size or a percentage) and, on photo sizes, borderless. Photos get
a smaller set. The footer counts the sheets of paper and warns before the
limits. Word documents and slides must be saved as PDF first. The page also
shows whether the printer is ready, any paper, ink or cover problems and how
many documents are waiting, and your print history, where you can cancel a
document that has not printed yet. If a print fails (paper jam, out of
paper), you get a notification.

The server lays out the sheets itself (Ghostscript) and sends CUPS a PDF with
one page per printed side, so the preview is drawn from exactly what the
printer gets. Black-and-white documents are converted to grey in the same pass,
so they use only black ink. Paper size, paper type, quality, two-sided and
borderless go to CUPS as job attributes.

Printing needs an account with *print documents* (every group that can send 3D
prints gets it). Each account can send 10 documents per 15 minutes, at most 60
sheets per document and 120 sheets per 24 hours. Staff with *control printers*
have no limits, can see everyone's prints and can cancel any of them.

Documents go through a CUPS container (`cups/`). It converts them to PWG
raster using the printer's driverless IPP Everywhere support, so no Brother
driver is needed. The queue's description is kept on a volume, so a printer
that is asleep when the site starts still gets a queue, and documents wait in
it.

### Configuration

Connect the printer to a network the server can reach (the 3D printers' Wi-Fi
works), and give it a fixed address with a DHCP reservation on the router.
Then set it in `.env`:

```
PAPER_PRINTER=Lab paper printer|192.168.2.110
```

and restart. `./logs.sh cups` shows `queue paper ready` once CUPS has reached
the printer. Until then it retries every 30 s, and the page shows the printer
as offline. If `PAPER_PRINTER` is unset, the page says no printer is set up.

## HTTPS

The site is always served over plain HTTP on port 80, and also over HTTPS on
port 443 for the address set in `.env`:

```
SITE_HOST=10.1.69.243
```

Apply it with `./restart.sh`. HTTP is never redirected. The certificate is
signed by Caddy's own local CA, so browsers warn until that CA is trusted.
Export the root certificate with:

```bash
docker compose exec caddy cat /data/caddy/pki/authorities/local/root.crt > rrc-root.crt
```

and import `rrc-root.crt` as a trusted root on each device. The CA lives in the
`caddy_data` volume and survives restarts and rebuilds.

`ALLOWED_ORIGINS` lists other origins allowed to call the API from a
browser. The site itself needs nothing there; left empty, no other site can
use the API through a visitor's browser.

Uploads are capped at the proxy: 220 MB for printer files, 15 MB for everything
else.

## Data and backups

All data is stored in Docker named volumes and survives `./stop.sh`,
`./start.sh`, reboots and rebuilds.

| Volume | Contents |
|---|---|
| `postgres_data` | Users, loans, bookings, threads and print history |
| `uploads_data` | Item photos and documents |

> **Warning:** `docker compose down -v` deletes these volumes. `./stop.sh`
> uses plain `down`, which is safe.

### Backing up

```bash
./backup.sh
```

This writes a single archive to `backups/` containing a full database dump,
every item photo, a copy of `.env`, and Caddy's local certificate authority (so
devices that trust the HTTPS certificate keep trusting it after a rebuild). The
site must be running; if the database or backend is down, or the photos cannot
be copied, the script fails rather than writing an incomplete archive.

> **Archives hold secrets** - the database password, printer access codes and
> the HTTPS CA's private key - as well as everyone's names and phone numbers.
> `backups/` and the archives are readable by their owner only. **Copy archives
> off this machine regularly** (a laptop, an encrypted drive): backups on the
> same disk as the site are lost with that disk, or with the account that owns
> them.

### Restoring

```bash
./restore.sh backups/rrc-backup-20260811-205403.tar.gz
```

After confirmation, this replaces the current database and photos with the
archive's contents. It first saves the current data to
`backups/rrc-pre-restore-*.tar.gz`, so a mistaken restore can be undone. The
backend is stopped during the restore and the database is restored in a single
transaction, so a broken dump changes nothing. An archive without photos leaves
existing photos in place. The HTTPS certificate authority is put back if the
archive has it. The archive's `.env` is saved as `backups/env-from-<archive>`
for you to compare; the live `.env` is never overwritten.

To move the site to a new machine: clone the repository, extract `env` from the
archive (`tar -xzf <archive> ./env`) and save it as `.env`, run `./start.sh`,
then restore.

### Automatic daily backups

`./backup.sh --cron` runs non-interactively: it prints nothing unless something
fails, keeps the newest 14 `rrc-backup-*` archives (`--keep N` to change), and
never prunes the safety copies made by `restore.sh`. It exits non-zero on
failure. `./setup.sh` offers to add it; to add it by hand, use the crontab of the
user that runs the site, who must be in the `docker` group:

```bash
30 2 * * * /home/USER/RRC-Inventory/backup.sh --cron >> /home/USER/RRC-Inventory/backups/backup.log 2>&1
```

An empty `backups/backup.log` means every run succeeded (a warning about the
certificate authority means Caddy was not running; everything else was saved).
Nightly archives sit on this machine - still copy one off it every week or so.

Admins can also export loans, bookings and print jobs as CSV from the Admin
page. CSV exports do not include photos and are not a substitute for
`./backup.sh`.

## Upgrading

```bash
./backup.sh            # always back up before pulling new code
git pull
./restart.sh --build   # rebuild the images and start the new version
```

Database migrations run automatically on start. See
[docs/RUNBOOK.md](docs/RUNBOOK.md) for step-by-step maintenance.

## Management commands

| Command | Purpose |
|---|---|
| `./setup.sh` | First-time setup; builds the Docker images |
| `./start.sh` | Start all services |
| `./stop.sh` | Stop all services and disable autostart |
| `./stop.sh --no-disable` | Stop all services but keep autostart (used by systemd) |
| `./restart.sh` | Restart, leaving autostart unchanged |
| `./restart.sh --build` | Rebuild images and restart |
| `./logs.sh` | Follow service logs |
| `./backup.sh` | Back up the database and photos (`--cron` for unattended runs) |
| `./restore.sh <archive>` | Restore a backup, saving a safety copy first |

## License

[MIT](LICENSE)

---

<p align="center">
  Created with ❤️ for the Robotics Research Centre<br>
  <a href="https://github.com/Srindot">Developer</a>
</p>
