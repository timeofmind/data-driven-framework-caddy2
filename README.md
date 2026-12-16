# data-driven-framework-caddy2

An app-agnostic [Caddy v2](https://caddyserver.com) HTTP handler that runs
data-driven applications. It contains no application: an application lives in its
own repository and is loaded through the handler.

```
my-app/                      ← the application (its own repo)
  app.yaml                   name, menu, sign-up text, where the rest is
  model/*.yaml               the data model: structure, constraints, relationships,
                             access rules and behaviour (data-driven-framework-go)
  pages/*.yaml               the interface: one file per page, with its interface views
  theme/                     the look: any template to replace, static/style.css …
  mobile/                    optional: templates that replace the theme's for a phone
```

The data model and the page files are both defined — and checked — by
[data-driven-framework-go](https://github.com/timeofmind/data-driven-framework-go):
the model by its `schema` package, the pages by its `ux` package (see its
[interface model](https://github.com/timeofmind/data-driven-framework-go/blob/main/docs/interface-model.md)),
drawn as HTML by its `web-ux` package. This handler is the server around them:

- **Routing**: each page file's path is served (`ux.Site.Match`), its interface views
  built (`ux.Engine.Build`) and drawn (`web-ux`); a POST to a page carries out what
  one of its views writes (`ux.Engine.Submit`) after the CSRF check. Paths no page,
  account route or API claims fall through to the next handler.
- **Accounts** for the model's `auth` class: sign-up, sign-in, sessions, `/me` (the
  signed-in person's page: their class's `default_for` page), and account deletion
  (a detail view's delete on their own record ends every session). `/signup` and
  `/login` take `next` (a path of the site, with or without the base path).
- **Guests**, when the auth class names a `guest` slot: a visitor who creates a row
  where the class says `access: guests` (a cart) is given a guest row (display "Guest")
  and a session on the spot — by a page's form or by `POST /api/v1/<class>`. Signing up
  fills that row in (the cart stays); signing in moves the guest's rows to the account
  (`runtime.Registry.Adopt`) and removes the guest. Guests are not signed in: `/me`,
  feeds and `access: signed_in` pages turn them away; `GET /api/v1/me` says `guest:
  true`.
- **The model's access rules**, applied to every page, list, choice and API call
  (by the framework).
- **The scripts** web-ux builds — the model's rules for forms, calendar drag, list
  reordering — at `/_dd/<name>.<hash>.js`, cached for good. The CSP allows only the
  site's own scripts (`script-src 'self'`).
- **Calendar feed**: a calendar view with `feed: true` gets `<its path>/feed`: each
  signed-in person's private iCalendar link (`<path>/feed/<token>.ics`) to subscribe to
  from Google Calendar ("From URL"), Apple Calendar or Outlook — that view's entries for
  them from six months back to eighteen ahead, as all-day events. Resetting the link
  cuts off the old one at once.
- **A directory of listeners** at `GET /api/v1/_listeners`: the listener types the
  framework supports, each with its settings and which are secrets (`listener.Infos`),
  for an admin page offering the services an admin may supply a key for.
- **The look vocabulary** at `GET /api/v1/_look`: the styles each type of view takes and
  what an arrangement can hold, as data (`ux.Look`, what `ddframework look --json` prints).
- **An admin backend in every app**, with the **Service Configuration** page at
  `/admin/services` (admins only; "Admin" in the default layout): the destinations the
  app's routing names — payments, mail, a bucket, a language model — each with the
  settings its listener type takes, drawn from the directory. What the routing file
  leaves out, above all the secrets, an admin supplies here; the values are kept in the
  framework class `FrameworkServiceSetting` (secrets sealed under `token_key_file`),
  the listener is opened again with them at once and at every start, and what was parked
  for it while it waited is delivered. A destination without all its settings no longer
  keeps the app from starting: it waits, parking what flows to it. See the framework's
  `docs/service-configuration.md`.
- **Times**: every datetime is a moment, kept in UTC and shown and typed in each
  viewer's own zone (the framework's `docs/data-model.md`, *Times*); there is nothing to
  configure. The API gives a moment as ISO 8601 UTC (`2026-12-02T02:00:00Z`) and reads a
  time written without an offset in the zone the request names (`X-DD-Timezone`, or the
  `dd_tz` cookie), else the app's `timezone` (UTC unless it names one).
- **Stats → Server** (`/admin/stats/server`, under **Stats** in the admin navigation, before Advanced): every node of
  the app as it is now — memory, the data held in memory, the reads answered from it, what waits for each listener —
  with their totals, asked again every fifteen seconds (`/_dd/stats/now`), and the same by the hour from the summary
  each node keeps of its hours (`FrameworkNodeHour`, also put on the routing layer under `hours`). Every admin's,
  unless `admin.yaml` gives its path a level. **Logs** (`/admin/logs`, under **Advanced**) is there when the routing
  names a log store (an `elasticsearch` listener with `role: append`): the distinct lines the app's nodes wrote in
  the last 14 days, read by that listener with the key it writes with (`/_dd/logs`). See the framework's
  `docs/stats.md`.
- **Stats → Google** (`/admin/stats/google`, under **Stats**), every live app's: a routing that names no `google`
  listener is given one by the handler (`google`, its `site` the app's `base_url`; a staging copy none). Where the
  DNS page does not keep the site's domain yet the page says so and leads there, and a zone that begins to work
  has the site verified again, as a domain. The
  site's Google Analytics tag and, with a Google account connected, its Analytics and Search Console figures
  (`/_dd/google/figures`, each of Google's answers kept an hour on the node). A measurement ID puts the framework's
  own tag on every page a visitor sees — not the admin area's, an error page, a staging copy's or a signed-in
  admin's — and opens the page policy to Google's hosts only while the tag is on; a bar asks the visitor first
  (`ask`, `regional` by `CF-IPCountry` or `X-Country-Code`, or `none`). **Connect Google** (`/_dd/google/connect`,
  back at `/_dd/google/callback`) keeps the account's grant sealed, chooses the stream that is the site's own and
  verifies the site for Search Console: by a TXT record through the zone the DNS page keeps, else by a meta tag on
  the home page. Every admin sees the page; connecting and its settings ask for Service Configuration's authority,
  and the listener is not listed there. See the framework's `docs/google-site-services.md`.
- **Data Manager** (`/admin/data`, under **Advanced** in the admin navigation, beside Service Configuration): every
  record type of the app's model with its fields (label, type, length, what the model
  says of each); a field whose values are unique opens a search, the value is looked up
  in the node's unique index, and the record that holds it is a form — or "Nothing
  found". A save is checked and routed like any other and sets only what was changed.
  The framework's own classes are not listed. It reaches every record whoever owns it,
  so it is the owners' alone unless `admin.yaml` gives `/admin/data` another level; an
  app with a page of its own at that path keeps it (the server's is at `/admin/_data`).
  The page is the framework's (`web-ux` `Site.DataManager`; docs/interface-model.md
  "Advanced, and the Data Manager").
- **Bot Protection** (`/admin/bot-protection`, with `bot_defence`): an app behind an
  edge whose bot defence (the hosting's hashcash, `wp_siteprotect`) challenges every
  write — POST, PUT, PATCH, DELETE — from a visitor it hasn't verified, and asks for a
  proof on each sign-up, sign-in and lost-password form. Every page the app draws asks
  for the edge's solver script (`bot_defence`'s path), whatever the theme's layout, so
  a visitor verifies in the background on the first page they open; the framework's
  scripts solve and send a write again when the edge challenges it. The page lists
  where the app takes writes (its own forms, each page with a form or action, the JSON
  API, the media library), all protected; an admin of level 1 or an owner unticks a
  path, or names another (`*` any one part), for a program that writes and can't solve.
  The opt-outs are kept in the app's data (`FrameworkBotExempt`, `dd_bot_exempt`),
  where the hosting reads them for the app's edge site. An app's own page at that path
  keeps it; the server's is then at `/admin/_bot-protection`.
- **DNS** (`/admin/dns`, with a `cloudflare` listener no class is routed to — a live
  app's `routing/dns.yaml`): in a live app's menu from the start. Until Cloudflare takes
  the zone's settings the page says how to set the domain up there (its DNS at
  Cloudflare, an API token for the zone alone) and asks for the zone and the token
  itself — Service Configuration's authority, kept sealed where that page keeps them,
  and Cloudflare is asked at once whether it takes them. Then it shows the zone's
  records as Cloudflare holds them, read on each visit, and adds, edits and deletes
  them there; the listener's `records` (what the app
  needs: its mail's SPF and DKIM, its domain's address) are put in place by the leader
  once the token works (each a question to the zone's listener, `Registry.Ask` with its
  action: `verify`, `list`, `put`, `delete`, `check`, `fulfil`), each once (`FrameworkDnsAdded`, `dd_dns_added`), so one an admin
  deleted is offered, not added back. An app's own page at that path keeps it; the
  server's is then at `/admin/_dns`.
- **Unused services** (on Service Configuration, closed until opened): every kind of
  service the server was built with that an owner has something to give (a key, an
  address), which they can activate for the app — the same kind more than once; the
  server names it (the kind, then `<kind>_2`: an owner is not asked for a name)
  (`unused.go`). A running service with nothing an owner must give — what it needs, the
  routing gave: the logging every built app has, a fetcher of pictures — is the app's
  permanent configuration and is not on the page at all (`caddy services` still lists it);
  one the routing marks `admin: hidden` never is, whatever its state. An activated service has its
  card, to be given its keys in advance; they are stored with the app's other settings,
  for every node. Nothing is sent to it and it is not part of the running app: the page
  says the next step is the app developer's, who hooks it up by naming it in the routing
  (`<name>: {type: <kind>}`) and saying what flows to it. It then opens with the settings
  the owner stored.
- **The services report** for whoever writes the app's routing (an app builder):
  `caddy services --app DIR [--dsn DSN] [--json]` (or `app.Services`) lists each service
  as Service Configuration has it — its kind; in the routing, or activated and waiting to
  be hooked up; the classes that flow to it; the settings an admin gave (a secret's value
  never shown); the settings the routing file gives (an admin's value for one of those is
  not used); and the required settings neither gives. Read from the app's files and its
  database (`--dsn`, or the variable its routing names); nothing is opened or sent. A
  service set up on the page first is then the one the routing names, and what an admin
  gave is not given again in the routing.
- **Payment Checkout** (`/admin/checkout`, when the routing names a `payment` listener;
  the framework's `docs/commerce.md`): every processor that listener has (PayPal, Stripe,
  Mollie, Square, Amazon Pay, Klarna, Razorpay, Mercado Pago) is a card with a tick box,
  closed until it is ticked; the ones ticked are the listener's providers. The cards
  are here and not on Service Configuration (which links here). Each processor in use is
  asked about its account on every visit (`Registry.Ask`, action `verify`: the keys work;
  Square's location and Stripe's account give their country and currency) and for its
  webhook (action `ensure_webhook`, on the leader), the store's country, currency (each
  payment listener's `currency`) and the countries it sells to, shipping (none by default;
  the countries shipped to and the shipping listeners' cards), the methods' words, and the
  offline ways to pay (Interac e-Transfer, in person, bank transfer, cheque) with the
  store's instructions. The store's settings are kept under `_checkout` in
  `FrameworkServiceSetting`; pages read them as `shop.ships`, `shop.currency`,
  `shop.country`. An app's own page at that path keeps it; the server's is then at
  `/admin/_checkout`.
- **The framework's orders**: the framework's `commerce` package, which the server takes
  with the app as every program does (`host.Load`): an app whose model names one of its
  classes (a class that `is_a: ShopItem`) gets the order classes, the cart, order, orders
  and admin order pages it doesn't have pages for, and `ShopPayment` routed to its
  payment listener, named by role (started while `new`, captured once `approved`,
  refunded on `refund`, asked about while it waits on its payer), each message naming
  the provider the payment is for.
- **The host**: what is not a feature — `app.yaml`, the app's loading, the node's start
  (stores, change log, cluster, timers) and sessions — is the framework's (`host`,
  `runtime` sessions); the server calls it (the framework's docs/app-features-as-yaml.md).
- **The payment step** (`pay.go`): the server takes no payment itself. A form creating a
  record whose route flows to the payment listener offers one way to pay per processor
  its owner ticked, with the offline ways the store turned on
  (`ux.Engine.Pay`); saved, it goes to the payment page `/_dd/pay/<resource>/<id>`, which
  follows the payment with `pay.js` and sends the payer to the processor. The processor
  returns the payer to `/_dd/pay/<resource>/<id>/return` (the `return_url` the route's
  template gives it), where the server records the payment approved with the processor's
  token for the signed-in payer whose payment it is (never an offline one; the payer can't
  write a payment's status themselves) — a save the route sends on to be captured — and
  `/cancel`; where the payer then goes is a path of the app only. A processor's webhook,
  `POST /_dd/pay/hook/<listener>/<provider>`, is pushed onto the routing layer as it came,
  with the provider it is for (`Registry.Push`). The app's routing says nothing about
  webhooks: the framework registers for them from what the payment listener's type says,
  so the listener reads the call and each payment it names is asked about at once. A
  processor is told the address when its card is ticked and saved.
- **Specification** (`/admin/specification`; `app/spec.go`) is the admin page where the
  app's admins read and edit its business-logic specification: what the app does, in
  plain words, free of how it is built. The app's own `spec/business-logic.md` is the
  version the running app was built from; a save on the page keeps a new version — the
  whole text, up to 1 MB, the admin who saved it, when — in the app's data, so it holds
  on every node and outlasts a restart and a redeploy: a head (`FrameworkSpecVersion`,
  table `dd_spec_versions`: `number`, `size`, `parts`, `saved_by`, `restored_from`,
  `created_at`) and the text in ordered parts (`FrameworkSpecPart`, table
  `dd_spec_parts`: `version`, `part`, `body`), each at most 60,000 bytes — a text
  column's worth in any store — and kept between two `|` guards so a store that trims a
  text loses nothing at a cut. The parts are written first and the head last; a version
  whose parts are not all there is not a version. An app with no
  `spec/business-logic.md` starts and runs all the same (the page offers to start one):
  it is the framework's `ddframework validate` that reports the missing file. **Saving changes that document and nothing else**: no listener is told, no
  job runs, the app stays as it is. Versions are numbered from 1 and never changed or
  deleted; History lists them and restores one by saving it again. The current text is
  the newest saved version, else the file; when it differs from the file the page says
  the specification has been edited since the app was built and shows the changes line
  by line. `spec/implementation.md`, where the app has it, is shown read-only. After a
  save the page lists, as advice only, what in the text reads like an implementation
  name. The page is a plain form with no script; it asks the level Services does.
  `caddy specification --app DIR [--dsn DSN] [--driver mysql|sqlite] [--json]` (or
  `app.Specification`) gives the app's builder the current text with its version, when
  and by whom it was saved, and whether it is ahead of the app's file; it reads the app's
  files and database and changes nothing. An app with a page of its own at
  `/admin/specification` keeps it, and the server's is at `/admin/_specification`.
- **The admin area** is the same in every app and styled by its theme: Service
  Configuration, **Media** (`/admin/media`) and **Admins** (`/admin/admins`) are the
  server's three sections (with **Sign-in**, **Bot Protection** and **DNS** when the app has them, and **Advanced** at the end of the menu, with **Service Configuration** and the **Data Manager** under it), and the app names its own in `admin.yaml` beside `app.yaml`
  (`sections: [{label, path, level}]`; without it, the app's pages under `/admin/`).
  **Admins** keeps the app's admins and their authority: the `admins` of the server's
  configuration are the owners (level 0, not changed in the app); others are added on
  the page by login with a level (1–99, lower is more authority), kept in the app's
  data (`FrameworkAdmin`), so a change holds on every node with no restart. An account
  that exists becomes an admin at once; anyone else is one after signing up through
  their sign-in link. **Admins sign in at a link of their own** (`/_dd/login?k=…`, made
  on the Admins page; the link is a record of every app's model, `FrameworkAdminLink`,
  which flows to the app's mail listener like any record routed to mail — by a route the
  handler gives the class unless the routing has its own): it asks for the
  password (or lets a new admin set one), is good for 1–365 days (30 by default)
  counted from the last sign-in through it, and `/login` refuses an admin's account.
  `caddy admin-link` remains the operator's way in when nobody has a link yet. A section or page that names a `level`
  is for admins whose own level is lower; an admin changes only admins of less
  authority than their own. See "Admins and their levels" in the framework's
  `docs/interface-model.md`. The layout draws the admin navigation on
  those pages for admins (a theme with its own `layout.html` renders `.AdminNav`). The
  Media page is the app's media library on the hosting: uploads (drag and drop), the
  grid with each file's address, alt text, delete. Its calls go to `/_dd/media/…` on this
  server — admin session and `X-CSRF-Token` — which relays them to `dd-media` with the
  node's token: `DD_MEDIA_URL` and `DD_MEDIA_TOKEN` in the process environment (the
  hosting gives every node both; `Config.MediaURL`/`MediaToken` in Go). A slot is
  answered with an `upload_token` (the presigned POST sealed under `token_key_file`, so
  any node of the cluster may take the file) and the file is streamed through to the
  bucket, never kept here. Without a token the page says the library is not available.
  A signed-in member who is not an admin may add a picture to formatted text (a
  `format: rich` slot's editor) the same way — a slot, its upload and its completion,
  each only with the slot's sealed token (never a `plain:` one), a JPEG, PNG, WebP or GIF
  up to 8 MB, 40 a day per node, recorded as `member <id>: <name>`; nothing else of the
  library is theirs. The editor is offered uploads only where a token key and a media
  token are both set. See the framework's `docs/interface-model.md`, "The admin area".
- **A notice when saved changes are not being stored**: a destination that keeps
  refusing an entry of the change log (a database that will not take a row) is shown
  to admins on every page of the admin area once it has gone on for a minute — which
  destination, the change, the reason, how many changes wait behind it — with any
  changes that were set aside (parked). Until then it was only in the server's log.
- **Sign-in providers** (`/admin/sign-in`, the Sign-in section of the admin area, for
  the admins who may see keys): an owner lets people sign in with an account they have
  elsewhere — Google, or any OpenID Connect provider — as well as with a password. An
  app has the page when its routing names a `signin` listener (`signin: {type:
  signin}`), the way a service is on the Service Configuration page when the routing
  names its listener; an app without one has no page and offers no provider.
  The page then shows the redirect address to
  register with the provider (`<the app's address>/_dd/signin/<provider>/callback`) and takes
  the client ID and secret, kept sealed with the service settings. Once a provider is
  switched on, the sign-in and sign-up pages offer "Continue with …". Accounts are matched by the email the provider says it verified;
  an unverified one is refused. Someone new gets an account where the app takes
  sign-ups; an account that already existed keeps its password, which is asked for
  once before the provider is joined to it (the app never checked who made the
  account), and after that its holder chooses either way at every sign-in. Admins are refused:
  they use their own sign-in links. The server calls a provider over https only, and
  never an address inside its own network.
- **The admin link** for an app's first admin: `caddy admin-link --token-key FILE
  --login EMAIL --base-url URL [--ttl 10m]` (or `app.AdminLink`) mints
  `/_dd/admin?token=…`, signed with the token key and naming one of the `admins`
  logins; opening it signs that account in, or leads to sign-up with the login fixed —
  allowed even when sign-up is off — and on to Service Configuration. Good for ten
  minutes by default, on any node, not single-use.
- **A JSON API** at `/api/v1/<resource>` for every class, with a generated OpenAPI 3
  document; `read: owner` fields only reach their owner. A record's computed values answer
  with its slots (get, list, create, update; framework v0.50.40) — each whose `when` holds
  and whose value is not null, and only to a viewer who may see every slot of the record's
  own it reads; a list loads the counts they read in one grouped query.
- **View indexes and kept values** (framework `docs/searches-at-scale.md`) are settled
  on start: on SQLite before serving, otherwise in the background, lists reading
  through their join classes until then. A node that can't settle — in a rolling
  upgrade, the first node restarted, while the others still run a version without the
  new index and refuse its rows — tries again (after 30 s, doubling to every 10 min)
  until it does.
- **Timed triggers**: the model's `at` triggers (a game's clock running out) are fired
  by the cluster's leader, or by the only node, through the normal save path; `timers off`
  in the `datadriven` block keeps a node from firing them.
- **Records from answers**: an `llm` template with `json: true` and `import: {class, link}`
  has its answer made into a record of that class (its import block: fields, children and
  their children — a workout's sets and intervals), owned by the asking record's owner,
  the new id written onto the asking record with its answered status, in one write; all
  or nothing. A refused write is retried with the kept answer, never by asking again.
- **Lists of a relationship**: a page's list `of:` a has_many shows what the relationship's
  `count` counts — its foreign key or `match`, and its `where` (framework v0.50.30).
- **Listeners** are the endpoints of `github.com/timeofmind/data-driven-framework-listeners`
  (mail, shipping, media and buckets, image, llm, http, openapi, cloudflare, imap,
  appbuilder, elasticsearch, the payment processors), imported here for their
  registration. Each is handed a message and gives a reply, and nothing else: the
  framework makes the message from the record and the route's template (the app's
  directory is `Registry.Dir`, its address `Registry.BaseURL`), keeps the reply on the
  record, retries and parks, and asks on the schedule the routing sets
  (`Registry.StartAsks`, on the leader: a build under way, an account's mail, a payment
  waiting on its payer). The handler attaches nothing to a listener and reaches into
  none: it checks the templates at start (`Registry.CheckTemplates`), pushes what comes in
  from outside onto the routing layer (`Registry.Push`: a webhook), and puts a question
  of its own to a service through `Registry.Ask` — a DNS zone as it is, whether a
  processor's keys work. It sends no mail of its own: a reset code and an admin's sign-in
  link are records, and reach mail by their routes. See that repository's `docs/how-the-framework-uses-listeners.md`.
- **Read your writes across the nodes**: every answer sets a `dd_seen` cookie with the
  newest change this node had applied, and every request waits (briefly) for the version
  the browser carries — so a page or API read a load balancer sends to the other node is
  never older than the browser's last write; the JSON API also takes `_seen` and answers
  `_version` / `X-DD-Version`.
- **A change the database refuses for good** (a safety net: a value it will not take, a
  statement past its time limit three times) is let go by the framework after the save
  was answered; the browser that made it — known by its CSRF token's hash, signed in or
  not (`runtime.WithBy`) — is told on its next page by a `dd_refused` cookie, shown once
  as a banner across the top of the window (each message is an error, red, or a warning,
  yellow; this one is an error): *The 'events' record could not be
  stored.* (`app/refused.go`).
- **Shops**: a shipping listener's quotes, the processors' test mode (`mode: test`: a
  payment is captured at once and nothing is charged), receipts by mail on an update, and
  the cart library served at `/_dd/cart.js`. See the framework's `docs/shop-library.md`.
- **File uploads** into an upload view's class (one with an `import` block): built-in
  readers for FIT (Garmin, COROS, Suunto, Wahoo, Polar), GPX, TCX and timing-system
  CSV produce device-neutral fields; the model's import block decides what they become.

## Build

```sh
go build -o caddy ./cmd/caddy      # standard Caddy + this handler
# or
xcaddy build --with github.com/timeofmind/data-driven-framework-caddy2
```

## Caddyfile

Only deployment settings go here; everything about the application is in its directory.

```caddyfile
example.com {
	datadriven [<base_path>] {
		app            /srv/my-app                    # the application directory
		database       mysql|sqlite <dsn>             # or:
		database_file  mysql|sqlite <file holding the DSN>
		admin          <login> [<login>...]           # e.g. emails with full access
		secure_cookies on|off                         # default on
		change_log     <dir> [<memory> [<disk>]]      # the change log, and the most it
		                                              # may hold: in memory, of changes
		                                              # waiting for a destination (16MB);
		                                              # on disk (1GB: saves are refused
		                                              # past it, a warning at a quarter)
		bot_defence    /siteprotect/hashcash.js       # behind an edge with the hosting's
		                                              # hashcash: every page asks for its
		                                              # solver; the Bot Protection page.
		                                              # An edge that marks a challenged
		                                              # write some other way: the header
		                                              # and its value after the path
		                                              # (X-SiteProtect challenge)
		staging        https://example.org            # a staging copy (a preview on a copy
		                                              # of the live data): mail, DNS and the
		                                              # app builder held, payments in test
		                                              # mode, a banner linking the live site
		framed_by      https://*.example.org          # the origins whose pages may show
		                                              # the app in a frame (a preview in the
		                                              # app builder): cookies a frame is sent
		                                              # (SameSite=None; Secure; Partitioned),
		                                              # each page tells its parent where it is
		                                              # and answers its asking what is on the
		                                              # screen, or to click or type: origins
		                                              # trusted with all the viewer can do
		session_ttl    720h
		uploads        <dir> [25MB]                   # keep originals; per-file limit
		token_key_file <file>                         # signs form tokens and admin links,
		                                              # seals the services' secrets; the
		                                              # same file on every node
	}
}
```

From the environment: `DD_MEDIA_URL` and `DD_MEDIA_TOKEN` (the hosting's media library
for the Media page; absent on a self-hosted app), and `DD_MEDIA_PUBLIC`, where the
library's files are served from: its origin is added to the pages' `img-src`, so a
picture the image listener drew or an admin uploaded shows (without it the browser
refuses any picture not on the app's own origin or in `image_hosts`).
`DD_GOOGLE_CLIENT_ID` and `DD_GOOGLE_CLIENT_SECRET` are the hosting's Google OAuth client
for Stats → Google: an owner connects their Google account with it, and it is never
stored. Its redirect address is the app's own `/_dd/google/callback`. Without them the
page asks the owner for a client of their own.

The handler answers its pages' paths, `/signup`, `/login`, `/logout`, `/me`, `/forgot`
and `/reset` (password reset is the app's own: a class of reset codes named by
`password_reset: {class: …}`, which belongs to the auth class and has `code`, `expires_at`
and `used_at`. The forgot page saves a record of it — good for `password_reset.expires`,
an hour — and what becomes of that is the app's routing: a mail listener with a template
holding `{{.base_url}}/reset?code={{.record.code}}`, or any other way the app sends it and
words it. **The handler sends no mail itself**; an app with no such class offers no reset.
The answer never says whether the account exists), a
calendar's `/feed`, `/admin/services`, `/admin/checkout`, `/admin/media`, `/admin/admins`, `/admin/specification`, `/static/…`, `/_dd/…` (scripts, `/_dd/pay/…`,
`/_dd/admin` for an admin link, `/_dd/media/…` for the Media page and members' pictures) and `/api/v1/…`;
everything else falls through to the next handler. A page file may not claim
`/admin/services` or `/admin/media`.

## app.yaml

```yaml
name: "My App"
tagline: "One line under the name"
model: [model/*.yaml]              # globs, relative to the app directory (default)
pages: [pages/*.yaml]              # default
theme: theme                       # default "theme"
mobile: mobile                     # default "mobile": templates for a phone (see Themes)
timezone: America/Vancouver        # "today", and the default for imports
currency: CAD                      # what money is shown in (as: money); none: dollars
signup: {enabled: true, intro: "Shown above the sign-up form"}
password_reset: {class: PasswordReset, expires: 1h}   # the app's class of reset codes, and how long one works; left out: no reset
image_hosts: [https://my-media.s3.us-east-1.amazonaws.com]   # origins pages may load pictures from besides the app's own (the CSP)
nav: [calendar, walks, routes]     # page names in the main menu
```

Unknown keys are errors.

## Themes

A theme replaces any of web-ux's templates by file name — `layout.html` (defining
`head` and `foot`, the frame of every page), `page.html`, the interface views'
`iv-list.html`, `iv-calendar.html`, `iv-detail.html`, `iv-form.html`,
`iv-chips.html`, `iv-upload.html`, `iv-text.html`, and `confirm`, `error`, `login`,
`signup`, `forgot`, `reset`, `feed` — and supplies `static/` (served at `/static/…`). Anything it leaves
out comes from the built-in look. An app's `mobile/` replaces any of those templates again
for a phone (its User-Agent, or `?dd_view=mobile|desktop`, kept in a cookie): the same
pages at the same addresses, drawn for a small screen (framework
`docs/interface-model.md`, "Mobile templates"). Calendar items and tags carry CSS classes for enum
values (`<slot>-<value>`, `tag-<value>`) so a theme can colour them.

## File readers

Uploaded files become these fields for the import block's expressions:
`sport, sub_sport, title, device, format, file_name, file_hash, start_utc,
start_local, date_local, elapsed_s, moving_s, distance_m, distance_km, ascent_m,
avg_hr, max_hr, calories, avg_cadence, avg_power_w, track_points`, and children
`laps` with `index, start_local, elapsed_s, moving_s, distance_m, distance_km,
ascent_m, avg_hr, max_hr`. Readers are pluggable (`importer.Register`).

## Security model

- Passwords: bcrypt. Sessions: random 256-bit tokens in HttpOnly, SameSite=Lax
  cookies; only their SHA-256 is stored.
- Changing an account's password takes the current one: on the profile form, and as
  `current_password` in an API `PATCH` (admins excepted).
- Admins (`admins` logins, and accounts whose model `auth: {admin: <slot>}` flag is set)
  bypass access rules and may set `write: admin` fields; an empty `admins` (e.g. an unset
  environment variable) grants nothing, and only an admin can set the flag.
- A record's party (`access: party` / `party_via`, e.g. a team's officers for a
  membership) may set only its `write: party` fields through the API, and create a row
  for someone else only where the model allows (`party_creates`); others' values for
  those fields are ignored, as in forms. Deletes follow `Registry.Deletable`.
- `/signup?<login>=…` fills in the login (an invitation's signup link); with a valid
  admin link token in `_admin` the login is the link's and sign-up is allowed even when
  off. An admin link is an HMAC of the token key naming the login and its expiry, refused
  for a login not in `admins`.
- The services' secrets (`/admin/services`) are sealed with AES-GCM under a key derived
  from `token_key_file` before they are stored, and never shown again; without a token
  key file the save is refused. Rows shared with a team (`access: shared`) are listed and returned to the
  owner's groupmates only; values hidden by `private_when` are left out of responses.
- CSRF: double-submit token on every form; API writes need `X-CSRF-Token`
  (from `GET /api/v1/me`).
- Rate limits per client IP on sign-up, sign-in, uploads, new guests and guests' writes
  (`app.yaml` `guests: {per_hour: 20, writes_per_hour: 60, display: Guest, keep_for: 30d}`;
  idle guests are swept after `keep_for` with what they own).
- Every API answer carries `X-CSRF-Token`; a visitor becoming a guest keeps their token.
- `GET/POST/DELETE /api/v1/_parked` (admins): entries a destination gave up on — list,
  replay one after mending what refused it, or drop it; `_stats` counts them.
- `DELETE /api/v1/_cache` (admins): drop what the data view holds in memory after a
  change made outside the framework (an administrator's SQL) — on every live node of
  the cluster, not only the one answering; 204 when all cleared, else 502 with
  `{cleared, failed}` naming the nodes that could not be reached.
- Strict Content-Security-Policy (only the site's own scripts; no inline script, no
  eval), `nosniff`, `frame-ancestors 'none'`.
- Every page write is declared by its interface view and enforced: a form writes only
  the fields it lists.
- Private records answer 404. Foreign keys are checked on every write: only rows you
  can read, and your own rows of owned classes, can be linked.
- Upload size limits per file and per request; originals stored under content-hash names.

## Development

```sh
go test ./...                                                       # SQLite
DDF_TEST_MYSQL_DSN='user:pw@unix(/run/mysqld/mysqld.sock)/scratch' go test ./...
```

Tests run against `app/testdata/walkclub`, a small fixture application (model,
pages, theme). The MySQL
run drops every table in the scratch database.

## License

Apache License 2.0 — see `LICENSE`.
