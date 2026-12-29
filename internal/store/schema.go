package store

// applicationID marks a project file, so that another SQLite file is not taken
// for one. It reads "Voig".
const applicationID = 0x566f6967

// migrations bring a file from one version to the next. A file of version n has
// run the first n. Never change one that was released: add another.
//
// Times are nanoseconds since 1970, and NULL when unknown. A column named
// something_id refers to the table something.
var migrations = []string{`
-- The bytes of bodies and sends, once each. data stops at 10 MB: it is cut when
-- it is shorter than size. The hash is that of all the bytes, NULL when they were
-- cut and a crash hid the end: nothing says that two of these are equal.
CREATE TABLE blob (
	id   INTEGER PRIMARY KEY,
	hash BLOB UNIQUE,
	size INTEGER NOT NULL,
	data BLOB NOT NULL
) STRICT;

CREATE TABLE sequence (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	actor    TEXT NOT NULL,
	at       INTEGER NOT NULL,
	ended_at INTEGER, -- NULL while it runs
	scheme   TEXT NOT NULL,
	host     TEXT NOT NULL,
	port     INTEGER NOT NULL,
	outcome  TEXT,
	error    TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX sequence_running ON sequence(id) WHERE ended_at IS NULL;

CREATE TABLE connection (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	sequence_id     INTEGER REFERENCES sequence, -- NULL for the browser
	position        INTEGER NOT NULL DEFAULT 0,  -- in the sequence
	name            TEXT NOT NULL DEFAULT '',
	actor           TEXT NOT NULL,
	scheme          TEXT NOT NULL,
	host            TEXT NOT NULL,
	port            INTEGER NOT NULL,
	protocol        TEXT NOT NULL DEFAULT 'http/1.1',
	client_protocol TEXT NOT NULL DEFAULT '', -- on the browser's side
	local           TEXT NOT NULL DEFAULT '',
	remote          TEXT NOT NULL DEFAULT '',
	dialed_at       INTEGER,
	connected_at    INTEGER,
	ready_at        INTEGER,
	tls             TEXT, -- JSON
	client_tls      TEXT, -- JSON, on the browser's side
	ended_at        INTEGER, -- NULL while it is open
	outcome         TEXT,
	error           TEXT NOT NULL DEFAULT '',
	unparsed        INTEGER NOT NULL DEFAULT 0, -- bytes sent in which no request was read, such as those of a tunnel
	leftover_id     INTEGER REFERENCES blob, -- what came after the last response expected
	leftover_at     INTEGER,
	leftover_exchange_id INTEGER REFERENCES exchange -- the one it is read with: the last answered before it
) STRICT;
CREATE INDEX connection_sequence ON connection(sequence_id);
CREATE INDEX connection_browser_open ON connection(id) WHERE sequence_id IS NULL AND ended_at IS NULL;

CREATE TABLE step (
	connection_id INTEGER NOT NULL REFERENCES connection,
	position      INTEGER NOT NULL,
	kind          TEXT NOT NULL,
	detail        TEXT NOT NULL, -- JSON
	started_at    INTEGER,
	ended_at      INTEGER,
	outcome       TEXT,
	responses     INTEGER NOT NULL DEFAULT 0,
	error         TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (connection_id, position)
) STRICT, WITHOUT ROWID;

-- The bytes sent on a connection are the first "written" bytes of each send, in
-- the order of id. Those of a sequence are recorded before the first one leaves.
-- Those of the browser are, once their request has left whole: before that, they
-- are in the journal.
CREATE TABLE send (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	connection_id INTEGER NOT NULL REFERENCES connection,
	step          INTEGER, -- NULL for the browser
	at            INTEGER NOT NULL,
	start         INTEGER NOT NULL, -- in the bytes sent on the connection
	blob_id       INTEGER NOT NULL REFERENCES blob,
	written       INTEGER, -- NULL when nobody knows: it runs, or a crash hid it
	writes        TEXT     -- JSON
) STRICT;
CREATE INDEX send_connection ON send(connection_id, start);
CREATE UNIQUE INDEX send_step ON send(connection_id, step) WHERE step IS NOT NULL;

-- What the pairing found. The columns from method on are derived from the bytes
-- and can be rebuilt. One of the browser is there from the head of its request
-- on, and stays open for as long as its response, or its WebSocket, lasts.
CREATE TABLE exchange (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	sequence_id   INTEGER REFERENCES sequence,
	connection_id INTEGER REFERENCES connection,
	base_id       INTEGER REFERENCES exchange, -- the exchange it replays
	actor         TEXT NOT NULL,
	at            INTEGER NOT NULL,
	scheme        TEXT NOT NULL,
	host          TEXT NOT NULL,
	port          INTEGER NOT NULL,
	assumed       INTEGER NOT NULL DEFAULT 0,
	unsent        TEXT NOT NULL DEFAULT '', -- why nothing left
	outcome       TEXT, -- how the response ended, NULL while it is open
	request_size  INTEGER NOT NULL DEFAULT 0,
	response_size INTEGER NOT NULL DEFAULT 0, -- of the body received
	wait          INTEGER, -- from the last byte sent to the first received, in ns, 0 if it came before
	method        TEXT NOT NULL DEFAULT '',
	path          TEXT NOT NULL DEFAULT '',
	status        INTEGER NOT NULL DEFAULT 0,
	type          TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX exchange_sequence ON exchange(sequence_id);
CREATE INDEX exchange_connection ON exchange(connection_id);
CREATE INDEX exchange_host ON exchange(host);

-- A range of the bytes sent on the connection. blob_id holds bytes that did not
-- leave: those of an unsent request, or those of the browser when a rule changed
-- them. In that case it is written with the head. When it holds a head that
-- announces a body and no body, the body left as the browser sent it.
CREATE TABLE request (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	exchange_id   INTEGER NOT NULL UNIQUE REFERENCES exchange,
	connection_id INTEGER REFERENCES connection,
	start         INTEGER, -- NULL when it did not leave
	size          INTEGER NOT NULL,
	blob_id       INTEGER REFERENCES blob,
	started_at    INTEGER,
	ended_at      INTEGER,
	complete      INTEGER NOT NULL
) STRICT;

CREATE TABLE response (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	exchange_id   INTEGER NOT NULL REFERENCES exchange,
	connection_id INTEGER NOT NULL REFERENCES connection,
	interim       INTEGER NOT NULL, -- an exchange has at most one that is not
	start         INTEGER NOT NULL, -- in the bytes received on the connection
	head          BLOB NOT NULL,
	blob_id       INTEGER REFERENCES blob, -- NULL without a body
	method        TEXT NOT NULL, -- of the request it was read as an answer to
	started_at    INTEGER,
	ended_at      INTEGER,
	complete      INTEGER NOT NULL
) STRICT;
CREATE INDEX response_exchange ON response(exchange_id);
CREATE UNIQUE INDEX response_final ON response(exchange_id) WHERE interim = 0;

-- WebSocket messages.
CREATE TABLE message (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	connection_id INTEGER NOT NULL REFERENCES connection,
	at            INTEGER NOT NULL,
	outgoing      INTEGER NOT NULL, -- towards the target
	opcode        INTEGER NOT NULL,
	blob_id       INTEGER NOT NULL REFERENCES blob
) STRICT;
CREATE INDEX message_connection ON message(connection_id);

CREATE TABLE tag (
	exchange_id INTEGER NOT NULL REFERENCES exchange,
	name        TEXT NOT NULL,
	actor       TEXT NOT NULL,
	at          INTEGER NOT NULL,
	PRIMARY KEY (exchange_id, name)
) STRICT, WITHOUT ROWID;

CREATE TABLE note (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	exchange_id INTEGER NOT NULL REFERENCES exchange,
	actor       TEXT NOT NULL,
	at          INTEGER NOT NULL,
	text        TEXT NOT NULL
) STRICT;
CREATE INDEX note_exchange ON note(exchange_id);

-- Every change of a setting. The last one of each name is in force.
CREATE TABLE setting (
	id    INTEGER PRIMARY KEY AUTOINCREMENT,
	name  TEXT NOT NULL,
	value TEXT NOT NULL, -- JSON
	actor TEXT NOT NULL,
	at    INTEGER NOT NULL
) STRICT;
CREATE INDEX setting_name ON setting(name, id);

-- What was sent and received and is not in the tables above yet, piece by piece.
-- For a sequence, that is all it did, until its end. For the browser, the request
-- on its way until it has left whole, and the response until it ends: a message
-- past 10 MB goes on without its data.
CREATE TABLE journal (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	connection_id INTEGER NOT NULL REFERENCES connection,
	outgoing      INTEGER NOT NULL, -- towards the target
	step          INTEGER, -- of the send that has the bytes, NULL when data has them
	start         INTEGER NOT NULL, -- in the bytes of that direction
	size          INTEGER NOT NULL,
	data          BLOB,    -- shorter than size when the rest was not kept
	started_at    INTEGER NOT NULL,
	ended_at      INTEGER NOT NULL
) STRICT;
CREATE INDEX journal_connection ON journal(connection_id);
`, `
-- What the rules of the proxy did on the exchange, one sentence each: a JSON
-- array of strings, or nothing.
ALTER TABLE exchange ADD COLUMN rules TEXT NOT NULL DEFAULT '';

-- What the browser received when a rule changed it. As for a request, a head that
-- announces a body and no body means that the body went on as it came.
ALTER TABLE response ADD COLUMN changed_id INTEGER REFERENCES blob;

-- Why the bytes of a message are not those that the peers read, or nothing.
ALTER TABLE message ADD COLUMN problem TEXT NOT NULL DEFAULT '';

-- The times when exchanges of the browser went on without being recorded, for lack
-- of room on the disk.
CREATE TABLE gap (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	started_at INTEGER NOT NULL,
	ended_at   INTEGER NOT NULL,
	exchanges  INTEGER NOT NULL,
	reason     TEXT NOT NULL
) STRICT;
`, `
-- What was asked for, when the bytes sent have the value of a secret in place of
-- its name: {{e412.cookie}}.
ALTER TABLE send ADD COLUMN template_id INTEGER REFERENCES blob;

-- The exchange that the sequence replays. Its own exchanges have it too, once they
-- are known.
ALTER TABLE sequence ADD COLUMN base_id INTEGER REFERENCES exchange;
CREATE INDEX exchange_base ON exchange(base_id) WHERE base_id IS NOT NULL;
`, `
-- HTTP/2. It has no text form: a request or a response is kept as a listing, one
-- field a line after the line "HTTP/2" (see engine/fields.go), then its body. The
-- protocol is the one spoken with the target.
ALTER TABLE exchange ADD COLUMN protocol TEXT NOT NULL DEFAULT 'http/1.1';
ALTER TABLE exchange ADD COLUMN stream INTEGER NOT NULL DEFAULT 0;
-- Why a side ended the stream, such as "RST_STREAM CANCEL", or nothing.
ALTER TABLE exchange ADD COLUMN reset TEXT NOT NULL DEFAULT '';

-- The listing of what left, body included. It is NULL in HTTP/1.1, where start and
-- size give the bytes, and until the request has left. size is that of the listing.
ALTER TABLE request ADD COLUMN listing_id INTEGER REFERENCES blob;

-- The stream that a step opened. The blob is then the listing of its request, and
-- "written" counts the bytes of it that left. The frames themselves are made from
-- it, always the same. NULL for bytes sent as given.
ALTER TABLE send ADD COLUMN stream INTEGER;

-- What a step of HTTP/2 found, in JSON, or nothing.
ALTER TABLE step ADD COLUMN result TEXT NOT NULL DEFAULT '';

-- In HTTP/2, a row is a part of a stream: "head" and "trailers" have the listing of
-- their fields, "data" a piece of the body, and "reset" the reason. start says
-- nothing then. final tells that nothing follows.
ALTER TABLE journal ADD COLUMN stream INTEGER NOT NULL DEFAULT 0;
ALTER TABLE journal ADD COLUMN kind TEXT NOT NULL DEFAULT '';
ALTER TABLE journal ADD COLUMN final INTEGER NOT NULL DEFAULT 0;
`, `
-- A Hookd server on which the project has hooks. Its address is not kept, only a hash
-- to know it again. The secret makes the hooks readable, and is empty in a copy.
CREATE TABLE collector (
	id     INTEGER PRIMARY KEY AUTOINCREMENT,
	server TEXT NOT NULL UNIQUE,
	secret TEXT NOT NULL
) STRICT;

-- An address that records who calls it, written before anything leaves. One of a
-- sequence takes the place of a name such as {{oob.http}}, and belongs to the exchange
-- whose request has it, once that is known.
CREATE TABLE hook (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	collector_id  INTEGER NOT NULL REFERENCES collector,
	name          TEXT NOT NULL,    -- on the server
	domain        TEXT NOT NULL,    -- of the server: the address is name.domain
	form          TEXT NOT NULL,    -- "", "http", "https" or "smtp"
	ttl           TEXT NOT NULL,    -- the life asked for, or nothing
	actor         TEXT NOT NULL,
	at            INTEGER NOT NULL,
	expires_at    INTEGER NOT NULL,
	sequence_id   INTEGER REFERENCES sequence, -- NULL for one made alone
	connection_id INTEGER REFERENCES connection,
	step          INTEGER,
	exchange_id   INTEGER REFERENCES exchange,
	-- The numbers of its interactions, on the server: the last one stored here, and the
	-- last one that the server was told to erase.
	last          INTEGER NOT NULL DEFAULT 0,
	acknowledged  INTEGER NOT NULL DEFAULT 0,
	lost          INTEGER NOT NULL DEFAULT 0, -- that the server erased before they were read
	skipped       INTEGER NOT NULL DEFAULT 0, -- read, and not kept for lack of room
	read_at       INTEGER, -- when the server last answered about it
	unknown       INTEGER NOT NULL DEFAULT 0, -- it said that it does not have it
	ended         TEXT NOT NULL DEFAULT ''    -- why it is no longer read
) STRICT;
CREATE UNIQUE INDEX hook_name ON hook(collector_id, name);
CREATE INDEX hook_live ON hook(collector_id) WHERE ended = '';
CREATE INDEX hook_exchange ON hook(exchange_id) WHERE exchange_id IS NOT NULL;
CREATE INDEX hook_connection ON hook(connection_id) WHERE connection_id IS NOT NULL;
CREATE INDEX hook_sequence ON hook(sequence_id) WHERE sequence_id IS NOT NULL;

-- What a hook received. data is the JSON that the server gave.
CREATE TABLE interaction (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	hook_id     INTEGER NOT NULL REFERENCES hook,
	number      INTEGER NOT NULL, -- on the server
	type        TEXT NOT NULL,    -- dns, http or smtp
	at          INTEGER NOT NULL,
	received_at INTEGER NOT NULL, -- here
	source      TEXT NOT NULL,
	data        BLOB NOT NULL,
	UNIQUE (hook_id, number)
) STRICT;

-- An account of the target. A row is never removed: the values stay secret.
CREATE TABLE identity (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	name     TEXT NOT NULL,
	hosts    TEXT NOT NULL, -- a JSON array, in the form of the scope
	actor    TEXT NOT NULL,
	at       INTEGER NOT NULL,
	ended_at INTEGER -- NULL while it is there
) STRICT;
CREATE UNIQUE INDEX identity_name ON identity(name) WHERE ended_at IS NULL;

-- What authenticates it. Those replaced or removed stay too.
CREATE TABLE credential (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	identity_id INTEGER NOT NULL REFERENCES identity,
	kind        TEXT NOT NULL, -- "cookie", "header" or "token"
	name        TEXT NOT NULL,
	value       BLOB NOT NULL,
	source      TEXT NOT NULL, -- the exchange it was taken from, or nothing
	actor       TEXT NOT NULL,
	at          INTEGER NOT NULL,
	ended_at    INTEGER
) STRICT;
CREATE INDEX credential_identity ON credential(identity_id);
`, `
-- What the agents asked, reads included. What the owner asks is not here.
CREATE TABLE call (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	actor    TEXT NOT NULL,
	at       INTEGER NOT NULL,
	ended_at INTEGER, -- NULL while it runs
	name     TEXT NOT NULL,             -- the operation, as the API names it
	about    TEXT NOT NULL,             -- the identifier that it names first, or nothing
	asked    TEXT NOT NULL,             -- the rest, in one line
	found    TEXT NOT NULL DEFAULT '',  -- what it got, in a few words
	error    TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX call_actor ON call(actor, id);
CREATE INDEX call_running ON call(id) WHERE ended_at IS NULL;
ALTER TABLE sequence ADD COLUMN call_id INTEGER REFERENCES call; -- the one that made it
CREATE INDEX sequence_call ON sequence(call_id) WHERE call_id IS NOT NULL;
`, `
-- The identity that a replay was asked as, "anonymous" included, or nothing. What was
-- sent says who it was, except for nobody: a cookie that is left may be of no account.
ALTER TABLE sequence ADD COLUMN sent_as TEXT NOT NULL DEFAULT '';
`, `
-- What a replay changed outside of its address, in a few words, or nothing: the line of a
-- replay has no other way to tell it.
ALTER TABLE sequence ADD COLUMN changed TEXT NOT NULL DEFAULT '';
`}
