package store

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"igrec.net/igrec/internal/word"

	"github.com/go-webauthn/webauthn/webauthn"
	_ "github.com/mattn/go-sqlite3"
)

type DB struct {
	*sql.DB
}

type User struct {
	ID                  int64
	Username            string
	Domain              string
	Email               string
	FediverseAcct       string
	EmailOptIn          bool
	TimestampPreference string
	MigrationTarget     string
	SuspendedAt         sql.NullTime
	CreatedAt           time.Time
}

type Post struct {
	ID        int64
	UserID    int64
	Username  string
	Word      string
	ImageURL  sql.NullString
	FocusX    float64
	FocusY    float64
	CreatedAt time.Time
	Quiet     bool
}

type Invite struct {
	Code      string
	InviterID sql.NullInt64
	UsedBy    sql.NullInt64
	CreatedAt time.Time
	UsedAt    sql.NullTime
}

type userScanner interface {
	Scan(dest ...any) error
}

const (
	userColumns                 = `id, username, domain, email, fediverse_acct, email_opt_in, timestamp_preference, migration_target, suspended_at, created_at`
	usersColumns                = `users.id, users.username, users.domain, users.email, users.fediverse_acct, users.email_opt_in, users.timestamp_preference, users.migration_target, users.suspended_at, users.created_at`
	activeUserFilter            = `users.suspended_at is null`
	activeOrUnstartedUserFilter = `(not exists (select 1 from posts own_posts where own_posts.user_id = users.id) or exists (select 1 from posts recent_own_posts where recent_own_posts.user_id = users.id and recent_own_posts.created_at >= datetime('now', '-1 year')))`
)

func scanUser(scanner userScanner, user *User) error {
	err := scanner.Scan(&user.ID, &user.Username, &user.Domain, &user.Email, &user.FediverseAcct, &user.EmailOptIn, &user.TimestampPreference, &user.MigrationTarget, &user.SuspendedAt, &user.CreatedAt)
	user.TimestampPreference = normalizeTimestampPreference(user.TimestampPreference)
	return err
}

type postScanner interface {
	Scan(dest ...any) error
}

func scanPost(scanner postScanner, post *Post) error {
	return scanner.Scan(&post.ID, &post.UserID, &post.Username, &post.Word, &post.ImageURL, &post.FocusX, &post.FocusY, &post.CreatedAt, &post.Quiet)
}

type DailyEmailCandidate struct {
	User         User
	Post         sql.Null[Post]
	SentCount    int
	PostedOnSend bool
}

type DailyPushCandidate struct {
	User      User
	Post      sql.Null[Post]
	SentCount int
}

type WebAuthnSession struct {
	ID        string
	UserID    sql.NullInt64
	Kind      string
	Data      []byte
	ExpiresAt time.Time
}

type ActivityPubKey struct {
	UserID        int64
	PrivateKeyPEM string
	PublicKeyPEM  string
}

type ActivityPubFollower struct {
	Actor string
	Inbox string
}

type APIToken struct {
	ID         int64
	UserID     int64
	Name       string
	Prefix     string
	CreatedAt  time.Time
	LastUsedAt sql.NullTime
}

type PushSubscription struct {
	UserID    int64
	Endpoint  string
	P256DH    string
	Auth      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

type ActivityPubDelivery struct {
	ID          int64
	UserID      int64
	Inbox       string
	Activity    []byte
	Attempts    int
	NextAt      time.Time
	LastError   string
	CreatedAt   time.Time
	DeliveredAt sql.NullTime
}

type AccountMigration struct {
	UserID      int64
	TargetActor string
	CreatedAt   time.Time
}

func Open(databaseURL string) (*DB, error) {
	driver, dsn, err := parseDatabaseURL(databaseURL)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return &DB{DB: db}, nil
}

func parseDatabaseURL(databaseURL string) (string, string, error) {
	if strings.HasPrefix(databaseURL, "sqlite://") {
		return "sqlite3", strings.TrimPrefix(databaseURL, "sqlite://"), nil
	}
	if databaseURL == "" {
		return "sqlite3", "igrec.db", nil
	}
	if strings.HasPrefix(databaseURL, "postgres://") || strings.HasPrefix(databaseURL, "postgresql://") {
		return "", "", errors.New("postgres is planned: add a pq/pgx driver and set DATABASE_URL")
	}
	return "sqlite3", databaseURL, nil
}

func (db *DB) Migrate() error {
	schema := `
create table if not exists users (
  id integer primary key autoincrement,
  username text not null unique,
  domain text not null default '',
  email text not null default '',
  fediverse_acct text not null default '',
  email_opt_in integer not null default 0,
  timestamp_preference text not null default 'smart',
  migration_target text not null default '',
  suspended_at datetime,
  created_at datetime not null default current_timestamp
);
create table if not exists invites (
  code text primary key,
  inviter_id integer references users(id),
  used_by integer references users(id),
  created_at datetime not null default current_timestamp,
  used_at datetime
);
create table if not exists invite_grants (
  user_id integer primary key references users(id),
  extra_invites integer not null default 0,
  updated_at datetime not null default current_timestamp
);
create table if not exists sessions (
  token_hash text primary key,
  user_id integer not null references users(id),
  created_at datetime not null default current_timestamp,
  expires_at datetime not null
);
create table if not exists login_tokens (
  token_hash text primary key,
  user_id integer not null references users(id),
  created_at datetime not null default current_timestamp,
  expires_at datetime not null,
  used_at datetime
);
create table if not exists auth_identities (
  id integer primary key autoincrement,
  user_id integer not null references users(id),
  provider text not null,
  subject text not null,
  created_at datetime not null default current_timestamp,
  updated_at datetime not null default current_timestamp,
  unique(provider, subject)
);
create table if not exists email_change_tokens (
  token_hash text primary key,
  user_id integer not null references users(id),
  email text not null,
  created_at datetime not null default current_timestamp,
  expires_at datetime not null,
  used_at datetime
);
create table if not exists passkeys (
  credential_id text primary key,
  user_id integer not null references users(id),
  name text not null default 'passkey',
  credential_json text not null,
  created_at datetime not null default current_timestamp,
  last_used_at datetime
);
create table if not exists webauthn_sessions (
  id text primary key,
  user_id integer references users(id),
  kind text not null,
  data text not null,
  created_at datetime not null default current_timestamp,
  expires_at datetime not null
);
create table if not exists posts (
  id integer primary key autoincrement,
  user_id integer not null references users(id),
  word text not null,
  image_url text,
  image_focus_x real not null default 0.5,
  image_focus_y real not null default 0.5,
  created_at datetime not null default current_timestamp
);
create index if not exists posts_created_at_idx on posts(created_at desc, id desc);
create index if not exists posts_user_word_idx on posts(user_id, word);
create unique index if not exists users_email_unique_idx on users(email) where email != '';
create index if not exists sessions_user_idx on sessions(user_id);
create index if not exists login_tokens_user_idx on login_tokens(user_id);
create index if not exists auth_identities_user_idx on auth_identities(user_id, provider);
create index if not exists email_change_tokens_user_idx on email_change_tokens(user_id);
create index if not exists passkeys_user_idx on passkeys(user_id);
create index if not exists webauthn_sessions_expires_idx on webauthn_sessions(expires_at);
create table if not exists follows (
  id integer primary key autoincrement,
  follower_actor text not null,
  user_id integer not null references users(id),
  inbox_url text not null,
  created_at datetime not null default current_timestamp,
  unique(follower_actor, user_id)
);
create table if not exists activitypub_keys (
  user_id integer primary key references users(id),
  private_key_pem text not null,
  public_key_pem text not null,
  created_at datetime not null default current_timestamp
);
create table if not exists user_follows (
  follower_user_id integer not null references users(id),
  followed_user_id integer not null references users(id),
  created_at datetime not null default current_timestamp,
  primary key(follower_user_id, followed_user_id)
);
create table if not exists daily_email_sends (
  user_id integer not null references users(id),
  sent_on text not null,
  sent_at datetime not null default current_timestamp,
  primary key(user_id, sent_on)
);
create table if not exists daily_push_sends (
  user_id integer not null references users(id),
  sent_on text not null,
  sent_at datetime not null default current_timestamp,
  primary key(user_id, sent_on)
);
create table if not exists email_unsubscribe_tokens (
  token text primary key,
  user_id integer not null unique references users(id),
  created_at datetime not null default current_timestamp
);
create table if not exists api_tokens (
  id integer primary key autoincrement,
  user_id integer not null references users(id),
  token_hash text not null unique,
  token_prefix text not null,
  name text not null default 'api token',
  created_at datetime not null default current_timestamp,
  last_used_at datetime
);
create index if not exists api_tokens_user_idx on api_tokens(user_id);
create table if not exists push_subscriptions (
  endpoint text primary key,
  user_id integer not null references users(id),
  p256dh text not null,
  auth text not null,
  created_at datetime not null default current_timestamp,
  updated_at datetime not null default current_timestamp
);
create index if not exists push_subscriptions_user_idx on push_subscriptions(user_id, updated_at desc);
create table if not exists rel_me_links (
  id integer primary key autoincrement,
  user_id integer not null references users(id),
  position integer not null,
  url text not null,
  created_at datetime not null default current_timestamp,
  unique(user_id, position)
);
create index if not exists rel_me_links_user_idx on rel_me_links(user_id, position);
create table if not exists activitypub_deliveries (
  id integer primary key autoincrement,
  user_id integer not null references users(id),
  inbox_url text not null,
  activity_json text not null,
  attempts integer not null default 0,
  next_at datetime not null default current_timestamp,
  last_error text not null default '',
  created_at datetime not null default current_timestamp,
  delivered_at datetime
);
create table if not exists account_migrations (
  user_id integer primary key references users(id),
  target_actor text not null,
  created_at datetime not null default current_timestamp
);
create index if not exists activitypub_deliveries_due_idx on activitypub_deliveries(delivered_at, next_at, id);
create index if not exists activitypub_deliveries_user_idx on activitypub_deliveries(user_id);
`
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	if _, err := db.Exec(`insert or ignore into auth_identities(user_id, provider, subject)
select id, 'email', lower(email) from users where email != ''`); err != nil {
		return err
	}
	if _, err := db.Exec(`insert or ignore into auth_identities(user_id, provider, subject)
select id, 'indieauth_domain', lower(domain) from users where domain != ''`); err != nil {
		return err
	}
	if err := db.ensureColumn("users", "timestamp_preference", "text not null default 'smart'"); err != nil {
		return err
	}
	if err := db.ensureColumn("users", "suspended_at", "datetime"); err != nil {
		return err
	}
	if err := db.ensureColumn("invites", "inviter_id", "integer references users(id)"); err != nil {
		return err
	}
	if err := db.ensureColumn("posts", "image_focus_x", "real not null default 0.5"); err != nil {
		return err
	}
	return db.ensureColumn("posts", "image_focus_y", "real not null default 0.5")
}

func (db *DB) ensureColumn(table, column, definition string) error {
	rows, err := db.Query(`pragma table_info(` + table + `)`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var defaultValue any
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = db.Exec(fmt.Sprintf(`alter table %s add column %s %s`, table, column, definition))
	return err
}

func (db *DB) EnsureLocalUser(username string) (User, error) {
	var user User
	err := scanUser(db.QueryRow(`select `+userColumns+` from users where username = ?`, username), &user)
	if err == nil {
		return user, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return user, err
	}
	res, err := db.Exec(`insert into users(username) values(?)`, username)
	if err != nil {
		return user, err
	}
	user.ID, _ = res.LastInsertId()
	user.Username = username
	user.TimestampPreference = "smart"
	user.CreatedAt = time.Now().UTC()
	return user, nil
}

func (db *DB) UserByUsername(username string) (User, error) {
	var user User
	err := scanUser(db.QueryRow(`select `+userColumns+` from users where username = ? and suspended_at is null`, username), &user)
	return user, err
}

func (db *DB) UserByID(id int64) (User, error) {
	var user User
	err := scanUser(db.QueryRow(`select `+userColumns+` from users where id = ?`, id), &user)
	return user, err
}

func (db *DB) InviterByUserID(userID int64) (User, error) {
	var user User
	err := scanUser(db.QueryRow(`
select `+usersColumns+`
from invites
join users on users.id = invites.inviter_id
where invites.used_by = ?
order by invites.used_at asc
limit 1`, userID), &user)
	return user, err
}

func (db *DB) UserByEmail(email string) (User, error) {
	var user User
	err := scanUser(db.QueryRow(`select `+userColumns+` from users where lower(email) = lower(?) and email != '' and suspended_at is null`, strings.TrimSpace(email)), &user)
	return user, err
}

func (db *DB) UserByDomain(domain string) (User, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	rows, err := db.Query(`select `+userColumns+` from users where lower(domain) = lower(?) and domain != '' and suspended_at is null order by id asc limit 2`, domain)
	if err != nil {
		return User{}, err
	}
	defer rows.Close()

	var users []User
	for rows.Next() {
		var user User
		if err := scanUser(rows, &user); err != nil {
			return User{}, err
		}
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return User{}, err
	}
	if len(users) != 1 {
		return User{}, sql.ErrNoRows
	}
	return users[0], nil
}

func normalizeAuthIdentity(provider, subject string) (string, string) {
	return strings.ToLower(strings.TrimSpace(provider)), strings.ToLower(strings.TrimSpace(subject))
}

func (db *DB) LinkAuthIdentity(userID int64, provider, subject string) error {
	provider, subject = normalizeAuthIdentity(provider, subject)
	if provider == "" || subject == "" {
		return errors.New("auth identity provider and subject are required")
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`
insert into auth_identities(user_id, provider, subject)
values(?, ?, ?)
on conflict(provider, subject) do update set updated_at = current_timestamp
where auth_identities.user_id = excluded.user_id`, userID, provider, subject); err != nil {
		return err
	}
	var linkedUserID int64
	if err := tx.QueryRow(`select user_id from auth_identities where provider = ? and subject = ?`, provider, subject).Scan(&linkedUserID); err != nil {
		return err
	}
	if linkedUserID != userID {
		return errors.New("auth identity is linked to another user")
	}
	return tx.Commit()
}

func (db *DB) UserByAuthIdentity(provider, subject string) (User, error) {
	provider, subject = normalizeAuthIdentity(provider, subject)
	var user User
	err := scanUser(db.QueryRow(`
select `+usersColumns+`
from auth_identities
join users on users.id = auth_identities.user_id
where auth_identities.provider = ? and auth_identities.subject = ? and `+activeUserFilter, provider, subject), &user)
	return user, err
}

func (db *DB) UserByFediverseAcct(acct string) (User, error) {
	acct = strings.ToLower(strings.TrimSpace(acct))
	rows, err := db.Query(`select `+userColumns+` from users where lower(fediverse_acct) = lower(?) and fediverse_acct != '' and suspended_at is null order by id asc limit 2`, acct)
	if err != nil {
		return User{}, err
	}
	defer rows.Close()

	var users []User
	for rows.Next() {
		var user User
		if err := scanUser(rows, &user); err != nil {
			return User{}, err
		}
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return User{}, err
	}
	if len(users) == 0 {
		return User{}, sql.ErrNoRows
	}
	if len(users) > 1 {
		return User{}, errors.New("multiple accounts use that fediverse handle")
	}
	return users[0], nil
}

func (db *DB) UserBySessionHash(tokenHash string) (User, error) {
	var user User
	err := scanUser(db.QueryRow(`
select `+usersColumns+`
from sessions join users on users.id = sessions.user_id
where sessions.token_hash = ? and sessions.expires_at > current_timestamp and `+activeUserFilter, tokenHash), &user)
	return user, err
}

func (db *DB) CreateUser(username, email string) (User, error) {
	tx, err := db.Begin()
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	id, err := createUser(tx, username, email)
	if err != nil {
		return User{}, err
	}
	if err := tx.Commit(); err != nil {
		return User{}, err
	}
	return db.UserByID(id)
}

// ErrInviteInvalid means that an invite does not exist or was already used.
var ErrInviteInvalid = errors.New("invite is not valid")

// JoinWithInvite uses up an invite and creates the account in one step, so an
// invite admits one person and is not lost when the name is taken.
func (db *DB) JoinWithInvite(code, username, email string) (User, error) {
	tx, err := db.Begin()
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`update invites set used_at = current_timestamp where code = ? and used_at is null`, code)
	if err != nil {
		return User{}, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return User{}, ErrInviteInvalid
	}
	// Names are matched exactly, so accounts from before this check keep
	// working. New ones must not look like an existing one.
	var taken int
	if err := tx.QueryRow(`select count(*) from users where lower(username) = lower(?)`, username).Scan(&taken); err != nil {
		return User{}, err
	}
	if taken > 0 {
		return User{}, errors.New("username is taken")
	}
	id, err := createUser(tx, username, email)
	if err != nil {
		return User{}, err
	}
	if _, err := tx.Exec(`update invites set used_by = ? where code = ?`, id, code); err != nil {
		return User{}, err
	}
	if err := tx.Commit(); err != nil {
		return User{}, err
	}
	return db.UserByID(id)
}

func createUser(tx *sql.Tx, username, email string) (int64, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	res, err := tx.Exec(`insert into users(username, email, timestamp_preference) values(?, ?, 'smart')`, username, email)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if email != "" {
		if _, err := tx.Exec(`insert into auth_identities(user_id, provider, subject) values(?, 'email', ?)`, id, email); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func (db *DB) CreateInvite(code string) error {
	_, err := db.Exec(`insert into invites(code) values(?)`, code)
	return err
}

func (db *DB) CreateInviteForUser(code string, inviterID int64) error {
	_, err := db.Exec(`insert into invites(code, inviter_id) values(?, ?)`, code, inviterID)
	return err
}

func (db *DB) InviteByCode(code string) (Invite, error) {
	var invite Invite
	err := db.QueryRow(`select code, inviter_id, used_by, created_at, used_at from invites where code = ?`, code).
		Scan(&invite.Code, &invite.InviterID, &invite.UsedBy, &invite.CreatedAt, &invite.UsedAt)
	return invite, err
}

func (db *DB) InvitesByInviter(inviterID int64) ([]Invite, error) {
	rows, err := db.Query(`select code, inviter_id, used_by, created_at, used_at from invites where inviter_id = ? order by created_at asc`, inviterID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var invites []Invite
	for rows.Next() {
		var invite Invite
		if err := rows.Scan(&invite.Code, &invite.InviterID, &invite.UsedBy, &invite.CreatedAt, &invite.UsedAt); err != nil {
			return nil, err
		}
		invites = append(invites, invite)
	}
	return invites, rows.Err()
}

func (db *DB) InviteCountByInviter(inviterID int64) (int, error) {
	var count int
	err := db.QueryRow(`select count(*) from invites where inviter_id = ?`, inviterID).Scan(&count)
	return count, err
}

func (db *DB) InviteLimitByInviter(inviterID int64) (int, error) {
	var extra int
	err := db.QueryRow(`select coalesce(extra_invites, 0) from invite_grants where user_id = ?`, inviterID).Scan(&extra)
	if errors.Is(err, sql.ErrNoRows) {
		return 3, nil
	}
	if err != nil {
		return 0, err
	}
	return 3 + extra, nil
}

func (db *DB) RecentInvites(limit int) ([]Invite, error) {
	if limit <= 0 {
		limit = 25
	}
	rows, err := db.Query(`select code, inviter_id, used_by, created_at, used_at from invites order by created_at desc limit ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var invites []Invite
	for rows.Next() {
		var invite Invite
		if err := rows.Scan(&invite.Code, &invite.InviterID, &invite.UsedBy, &invite.CreatedAt, &invite.UsedAt); err != nil {
			return nil, err
		}
		invites = append(invites, invite)
	}
	return invites, rows.Err()
}

func (db *DB) RevokeUnusedInvite(code string) error {
	res, err := db.Exec(`delete from invites where code = ? and used_at is null`, strings.TrimSpace(code))
	if err != nil {
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (db *DB) UseInvite(code string, userID int64) error {
	res, err := db.Exec(`update invites set used_by = ?, used_at = current_timestamp where code = ? and used_at is null`, userID, code)
	if err != nil {
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (db *DB) RecentUsers(limit int) ([]User, error) {
	if limit <= 0 {
		limit = 25
	}
	rows, err := db.Query(`select `+userColumns+` from users order by created_at desc, id desc limit ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []User
	for rows.Next() {
		var user User
		if err := scanUser(rows, &user); err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

func (db *DB) SuspendUser(userID int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`update users set suspended_at = current_timestamp where id = ? and suspended_at is null`, userID)
	if err != nil {
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.Exec(`delete from sessions where user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) UnsuspendUser(userID int64) error {
	res, err := db.Exec(`update users set suspended_at = null where id = ? and suspended_at is not null`, userID)
	if err != nil {
		return err
	}
	rows, _ := res.RowsAffected()
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (db *DB) CreateUserFollow(followerID, followedID int64) error {
	_, err := db.CreateUserFollowChanged(followerID, followedID)
	return err
}

func (db *DB) CreateUserFollowChanged(followerID, followedID int64) (bool, error) {
	if followerID == followedID {
		return false, nil
	}
	res, err := db.Exec(`insert or ignore into user_follows(follower_user_id, followed_user_id) values(?, ?)`, followerID, followedID)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return rows > 0, nil
}

func (db *DB) DeleteUserFollow(followerID, followedID int64) error {
	_, err := db.Exec(`delete from user_follows where follower_user_id = ? and followed_user_id = ?`, followerID, followedID)
	return err
}

func (db *DB) UserFollows(followerID, followedID int64) (bool, error) {
	var found int
	err := db.QueryRow(`select 1 from user_follows where follower_user_id = ? and followed_user_id = ?`, followerID, followedID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (db *DB) ActivityPubKey(userID int64) (ActivityPubKey, error) {
	var key ActivityPubKey
	err := db.QueryRow(`select user_id, private_key_pem, public_key_pem from activitypub_keys where user_id = ?`, userID).
		Scan(&key.UserID, &key.PrivateKeyPEM, &key.PublicKeyPEM)
	return key, err
}

// CreateActivityPubKey stores the key unless the user has one already: other
// servers remember the first key they saw.
func (db *DB) CreateActivityPubKey(userID int64, privateKeyPEM, publicKeyPEM string) error {
	_, err := db.Exec(`insert into activitypub_keys(user_id, private_key_pem, public_key_pem) values(?, ?, ?)
on conflict(user_id) do nothing`, userID, privateKeyPEM, publicKeyPEM)
	return err
}

func (db *DB) UpsertActivityPubFollower(userID int64, actor, inbox string) error {
	_, err := db.Exec(`insert into follows(follower_actor, user_id, inbox_url) values(?, ?, ?)
on conflict(follower_actor, user_id) do update set inbox_url = excluded.inbox_url`, actor, userID, inbox)
	return err
}

func (db *DB) DeleteActivityPubFollower(userID int64, actor string) error {
	_, err := db.Exec(`delete from follows where user_id = ? and follower_actor = ?`, userID, actor)
	return err
}

func (db *DB) MoveActivityPubFollower(userID int64, oldActor, newActor, inbox string) (bool, error) {
	if oldActor == "" || newActor == "" || oldActor == newActor {
		return false, nil
	}
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`delete from follows where user_id = ? and follower_actor = ?`, userID, oldActor)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if rows == 0 {
		return false, tx.Commit()
	}
	if _, err := tx.Exec(`insert into follows(follower_actor, user_id, inbox_url) values(?, ?, ?)
on conflict(follower_actor, user_id) do update set inbox_url = excluded.inbox_url`, newActor, userID, inbox); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (db *DB) ActivityPubFollowers(userID int64) ([]ActivityPubFollower, error) {
	rows, err := db.Query(`select follower_actor, inbox_url from follows where user_id = ? order by created_at asc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var followers []ActivityPubFollower
	for rows.Next() {
		var follower ActivityPubFollower
		if err := rows.Scan(&follower.Actor, &follower.Inbox); err != nil {
			return nil, err
		}
		followers = append(followers, follower)
	}
	return followers, rows.Err()
}

func (db *DB) UserFriends(userID int64) ([]User, error) {
	rows, err := db.Query(`
select `+usersColumns+`
from user_follows
join users on users.id = user_follows.followed_user_id
where user_follows.follower_user_id = ? and `+activeUserFilter+`
order by lower(users.username) asc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []User
	for rows.Next() {
		var user User
		if err := scanUser(rows, &user); err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

func (db *DB) FriendPosts(userID int64, limit int) ([]Post, error) {
	return db.posts(`where posts.user_id in (select followed_user_id from user_follows where follower_user_id = ?) and exists (select 1 from posts recent_author_posts where recent_author_posts.user_id = posts.user_id and recent_author_posts.created_at >= datetime('now', '-1 year'))`, limit, userID)
}

func (db *DB) FriendPostsBefore(userID, beforeID int64, limit int) ([]Post, error) {
	if beforeID > 0 {
		return db.posts(`where posts.user_id in (select followed_user_id from user_follows where follower_user_id = ?) and exists (select 1 from posts recent_author_posts where recent_author_posts.user_id = posts.user_id and recent_author_posts.created_at >= datetime('now', '-1 year')) and posts.id < ?`, limit, userID, beforeID)
	}
	return db.FriendPosts(userID, limit)
}

func (db *DB) CreateSession(tokenHash string, userID int64, expiresAt time.Time) error {
	_, err := db.Exec(`insert into sessions(token_hash, user_id, expires_at) values(?, ?, ?)`, tokenHash, userID, expiresAt.UTC())
	return err
}

func (db *DB) DeleteSession(tokenHash string) error {
	_, err := db.Exec(`delete from sessions where token_hash = ?`, tokenHash)
	return err
}

func (db *DB) CreateLoginToken(tokenHash string, userID int64, expiresAt time.Time) error {
	_, err := db.Exec(`insert into login_tokens(token_hash, user_id, expires_at) values(?, ?, ?)`, tokenHash, userID, expiresAt.UTC())
	return err
}

func (db *DB) UseLoginToken(tokenHash string) (User, error) {
	tx, err := db.Begin()
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()

	var user User
	err = scanUser(tx.QueryRow(`
select `+usersColumns+`
from login_tokens join users on users.id = login_tokens.user_id
where login_tokens.token_hash = ? and login_tokens.used_at is null and login_tokens.expires_at > current_timestamp and `+activeUserFilter, tokenHash), &user)
	if err != nil {
		return User{}, err
	}
	if _, err := tx.Exec(`update login_tokens set used_at = current_timestamp where token_hash = ?`, tokenHash); err != nil {
		return User{}, err
	}
	if err := tx.Commit(); err != nil {
		return User{}, err
	}
	return user, nil
}

func (db *DB) CreateEmailChangeToken(tokenHash string, userID int64, email string, expiresAt time.Time) error {
	_, err := db.Exec(`insert into email_change_tokens(token_hash, user_id, email, expires_at) values(?, ?, ?, ?)`, tokenHash, userID, strings.ToLower(strings.TrimSpace(email)), expiresAt.UTC())
	return err
}

func (db *DB) UseEmailChangeToken(tokenHash string) (User, error) {
	tx, err := db.Begin()
	if err != nil {
		return User{}, err
	}
	defer tx.Rollback()

	var userID int64
	var email string
	err = tx.QueryRow(`
select user_id, email
from email_change_tokens
where token_hash = ? and used_at is null and expires_at > current_timestamp`, tokenHash).
		Scan(&userID, &email)
	if err != nil {
		return User{}, err
	}
	if _, err := tx.Exec(`update users set email = ? where id = ?`, email, userID); err != nil {
		return User{}, err
	}
	if _, err := tx.Exec(`delete from auth_identities where user_id = ? and provider = 'email'`, userID); err != nil {
		return User{}, err
	}
	if _, err := tx.Exec(`insert into auth_identities(user_id, provider, subject) values(?, 'email', lower(?))`, userID, email); err != nil {
		return User{}, err
	}
	if _, err := tx.Exec(`update email_change_tokens set used_at = current_timestamp where token_hash = ?`, tokenHash); err != nil {
		return User{}, err
	}
	if err := tx.Commit(); err != nil {
		return User{}, err
	}

	var user User
	err = scanUser(db.QueryRow(`select `+userColumns+` from users where id = ?`, userID), &user)
	return user, err
}

func (db *DB) UpdateTimestampPreference(userID int64, preference string) error {
	_, err := db.Exec(`update users set timestamp_preference = ? where id = ?`, normalizeTimestampPreference(preference), userID)
	return err
}

func (db *DB) UpdateSettings(userID int64, preference string, emailOptIn bool, fediverseAcct, migrationTarget string) error {
	optIn := 0
	if emailOptIn {
		optIn = 1
	}
	_, err := db.Exec(`update users set timestamp_preference = ?, email_opt_in = ?, fediverse_acct = ?, migration_target = ? where id = ?`,
		normalizeTimestampPreference(preference), optIn, strings.TrimSpace(fediverseAcct), strings.TrimSpace(migrationTarget), userID)
	return err
}

func (db *DB) UpdateSettingsProfile(userID int64, preference string, emailOptIn bool, fediverseAcct, migrationTarget string, relMeLinks []string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	optIn := 0
	if emailOptIn {
		optIn = 1
	}
	if _, err := tx.Exec(`update users set timestamp_preference = ?, email_opt_in = ?, fediverse_acct = ?, migration_target = ? where id = ?`,
		normalizeTimestampPreference(preference), optIn, strings.TrimSpace(fediverseAcct), strings.TrimSpace(migrationTarget), userID); err != nil {
		return err
	}
	if _, err := tx.Exec(`delete from rel_me_links where user_id = ?`, userID); err != nil {
		return err
	}
	for i, link := range relMeLinks {
		if _, err := tx.Exec(`insert into rel_me_links(user_id, position, url) values(?, ?, ?)`, userID, i, strings.TrimSpace(link)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) SetEmailOptIn(userID int64, emailOptIn bool) error {
	optIn := 0
	if emailOptIn {
		optIn = 1
	}
	_, err := db.Exec(`update users set email_opt_in = ? where id = ?`, optIn, userID)
	return err
}

func (db *DB) CreateAPIToken(userID int64, tokenHash, prefix, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "api token"
	}
	_, err := db.Exec(`insert into api_tokens(user_id, token_hash, token_prefix, name) values(?, ?, ?, ?)`, userID, tokenHash, prefix, name)
	return err
}

func (db *DB) UpsertPushSubscription(userID int64, endpoint, p256dh, auth string) error {
	endpoint = strings.TrimSpace(endpoint)
	p256dh = strings.TrimSpace(p256dh)
	auth = strings.TrimSpace(auth)
	_, err := db.Exec(`
insert into push_subscriptions(endpoint, user_id, p256dh, auth)
values(?, ?, ?, ?)
on conflict(endpoint) do update set
  user_id = excluded.user_id,
  p256dh = excluded.p256dh,
  auth = excluded.auth,
  updated_at = current_timestamp
`, endpoint, userID, p256dh, auth)
	return err
}

func (db *DB) DeletePushSubscription(userID int64, endpoint string) error {
	_, err := db.Exec(`delete from push_subscriptions where user_id = ? and endpoint = ?`, userID, strings.TrimSpace(endpoint))
	return err
}

func (db *DB) PushSubscriptionsByUser(userID int64) ([]PushSubscription, error) {
	rows, err := db.Query(`
select user_id, endpoint, p256dh, auth, created_at, updated_at
from push_subscriptions
where user_id = ?
order by updated_at desc, created_at desc, endpoint asc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var subscriptions []PushSubscription
	for rows.Next() {
		var subscription PushSubscription
		if err := rows.Scan(&subscription.UserID, &subscription.Endpoint, &subscription.P256DH, &subscription.Auth, &subscription.CreatedAt, &subscription.UpdatedAt); err != nil {
			return nil, err
		}
		subscriptions = append(subscriptions, subscription)
	}
	return subscriptions, rows.Err()
}

func (db *DB) PushSubscriptionCountByUser(userID int64) (int, error) {
	var count int
	err := db.QueryRow(`select count(*) from push_subscriptions where user_id = ?`, userID).Scan(&count)
	return count, err
}

func (db *DB) ReplaceRelMeLinks(userID int64, links []string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`delete from rel_me_links where user_id = ?`, userID); err != nil {
		return err
	}
	for i, link := range links {
		if _, err := tx.Exec(`insert into rel_me_links(user_id, position, url) values(?, ?, ?)`, userID, i, strings.TrimSpace(link)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) RelMeLinksByUser(userID int64) ([]string, error) {
	rows, err := db.Query(`select url from rel_me_links where user_id = ? order by position asc, id asc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var links []string
	for rows.Next() {
		var link string
		if err := rows.Scan(&link); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

func (db *DB) DeleteAPIToken(userID, tokenID int64) error {
	_, err := db.Exec(`delete from api_tokens where user_id = ? and id = ?`, userID, tokenID)
	return err
}

func (db *DB) APITokensByUser(userID int64) ([]APIToken, error) {
	rows, err := db.Query(`select id, user_id, name, token_prefix, created_at, last_used_at from api_tokens where user_id = ? order by created_at desc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tokens []APIToken
	for rows.Next() {
		var token APIToken
		if err := rows.Scan(&token.ID, &token.UserID, &token.Name, &token.Prefix, &token.CreatedAt, &token.LastUsedAt); err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	return tokens, rows.Err()
}

func (db *DB) UserByAPITokenHash(tokenHash string) (User, error) {
	var user User
	err := scanUser(db.QueryRow(`
select `+usersColumns+`
from api_tokens join users on users.id = api_tokens.user_id
where api_tokens.token_hash = ? and `+activeUserFilter, tokenHash), &user)
	if err != nil {
		return User{}, err
	}
	_, _ = db.Exec(`update api_tokens set last_used_at = current_timestamp where token_hash = ?`, tokenHash)
	return user, nil
}

func (db *DB) EnqueueActivityPubDelivery(userID int64, inbox string, activity []byte, nextAt time.Time, lastError string) error {
	_, err := db.Exec(`insert into activitypub_deliveries(user_id, inbox_url, activity_json, next_at, last_error) values(?, ?, ?, ?, ?)`,
		userID, inbox, string(activity), nextAt.UTC(), lastError)
	return err
}

func (db *DB) AccountMigrationByUser(userID int64) (AccountMigration, error) {
	var migration AccountMigration
	err := db.QueryRow(`select user_id, target_actor, created_at from account_migrations where user_id = ?`, userID).
		Scan(&migration.UserID, &migration.TargetActor, &migration.CreatedAt)
	return migration, err
}

func (db *DB) StartAccountMigration(userID int64, targetActor string, inboxes []string, activity []byte) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`insert into account_migrations(user_id, target_actor) values(?, ?)`, userID, strings.TrimSpace(targetActor)); err != nil {
		return err
	}
	for _, inbox := range inboxes {
		if _, err := tx.Exec(`insert into activitypub_deliveries(user_id, inbox_url, activity_json, next_at) values(?, ?, ?, ?)`,
			userID, inbox, string(activity), time.Now().UTC()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) DueActivityPubDeliveries(now time.Time, limit int) ([]ActivityPubDelivery, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := db.Query(`
select id, user_id, inbox_url, activity_json, attempts, next_at, last_error, created_at, delivered_at
from activitypub_deliveries
where delivered_at is null and next_at <= ?
order by next_at asc, id asc
limit ?`, now.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var deliveries []ActivityPubDelivery
	for rows.Next() {
		var delivery ActivityPubDelivery
		var activity string
		if err := rows.Scan(&delivery.ID, &delivery.UserID, &delivery.Inbox, &activity, &delivery.Attempts, &delivery.NextAt, &delivery.LastError, &delivery.CreatedAt, &delivery.DeliveredAt); err != nil {
			return nil, err
		}
		delivery.Activity = []byte(activity)
		deliveries = append(deliveries, delivery)
	}
	return deliveries, rows.Err()
}

func (db *DB) MarkActivityPubDeliveryDelivered(id int64) error {
	_, err := db.Exec(`update activitypub_deliveries set delivered_at = current_timestamp where id = ?`, id)
	return err
}

func (db *DB) MarkActivityPubDeliveryFailed(id int64, attempts int, nextAt time.Time, lastError string) error {
	if len(lastError) > 1000 {
		lastError = lastError[:1000]
	}
	_, err := db.Exec(`update activitypub_deliveries set attempts = ?, next_at = ?, last_error = ? where id = ?`, attempts, nextAt.UTC(), lastError, id)
	return err
}

func (db *DB) DeleteActivityPubDelivery(id int64) error {
	_, err := db.Exec(`delete from activitypub_deliveries where id = ?`, id)
	return err
}

// DeleteActivityPubInbox forgets an inbox that no longer exists: its followers
// and whatever still waits for it.
func (db *DB) DeleteActivityPubInbox(inbox string) error {
	if _, err := db.Exec(`delete from follows where inbox_url = ?`, inbox); err != nil {
		return err
	}
	_, err := db.Exec(`delete from activitypub_deliveries where inbox_url = ? and delivered_at is null`, inbox)
	return err
}

func (db *DB) PruneDeliveredActivityPubDeliveries(before time.Time) (int64, error) {
	res, err := db.Exec(`delete from activitypub_deliveries where delivered_at is not null and delivered_at < ?`, before.UTC())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (db *DB) DeleteUser(userID int64) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	statements := []string{
		`delete from sessions where user_id = ?`,
		`delete from login_tokens where user_id = ?`,
		`delete from auth_identities where user_id = ?`,
		`delete from email_change_tokens where user_id = ?`,
		`delete from passkeys where user_id = ?`,
		`delete from webauthn_sessions where user_id = ?`,
		`delete from posts where user_id = ?`,
		`delete from follows where user_id = ?`,
		`delete from activitypub_keys where user_id = ?`,
		`delete from activitypub_deliveries where user_id = ?`,
		`delete from account_migrations where user_id = ?`,
		`delete from api_tokens where user_id = ?`,
		`delete from push_subscriptions where user_id = ?`,
		`delete from rel_me_links where user_id = ?`,
		`delete from user_follows where follower_user_id = ? or followed_user_id = ?`,
		`delete from daily_email_sends where user_id = ?`,
		`delete from daily_push_sends where user_id = ?`,
		`delete from email_unsubscribe_tokens where user_id = ?`,
		`delete from invite_grants where user_id = ?`,
		`delete from invites where inviter_id = ?`,
	}
	for _, stmt := range statements {
		args := []any{userID}
		if strings.Count(stmt, "?") == 2 {
			args = append(args, userID)
		}
		if _, err := tx.Exec(stmt, args...); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`update invites set used_by = null where used_by = ?`, userID); err != nil {
		return err
	}

	res, err := tx.Exec(`delete from users where id = ?`, userID)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

func (db *DB) UnsubscribeTokenForUser(userID int64, tokenFactory func() (string, error)) (string, error) {
	var existing string
	err := db.QueryRow(`select token from email_unsubscribe_tokens where user_id = ?`, userID).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	for tries := 0; tries < 4; tries++ {
		token, err := tokenFactory()
		if err != nil {
			return "", err
		}
		_, err = db.Exec(`insert into email_unsubscribe_tokens(token, user_id) values(?, ?)`, token, userID)
		if err == nil {
			return token, nil
		}
	}
	return "", errors.New("could not create unsubscribe token")
}

func (db *DB) UserByUnsubscribeToken(token string) (User, error) {
	var user User
	err := scanUser(db.QueryRow(`
select `+usersColumns+`
from email_unsubscribe_tokens
join users on users.id = email_unsubscribe_tokens.user_id
where email_unsubscribe_tokens.token = ?`, token), &user)
	return user, err
}

func (db *DB) DailyEmailCandidates(sentOn string, limit int) ([]DailyEmailCandidate, error) {
	rows, err := db.Query(`
select `+usersColumns+`,
       posts.id, posts.user_id, post_users.username, posts.word, posts.image_url, posts.image_focus_x, posts.image_focus_y, posts.created_at,
       coalesce((select max(author_posts.created_at) < datetime('now', '-1 year') from posts author_posts where author_posts.user_id = post_users.id), 0),
       (select count(*) from daily_email_sends all_sends where all_sends.user_id = users.id),
       exists(select 1 from posts own_posts where own_posts.user_id = users.id and date(own_posts.created_at) = ?)
from users
left join daily_email_sends on daily_email_sends.user_id = users.id and daily_email_sends.sent_on = ?
left join posts on posts.id = (
  select posts.id
  from posts
  where (
    posts.user_id in (select followed_user_id from user_follows where follower_user_id = users.id)
    or (
      not exists (select 1 from user_follows where follower_user_id = users.id)
      and posts.user_id != users.id
    )
  )
  and posts.user_id not in (select id from users suspended_authors where suspended_at is not null)
  and exists (select 1 from posts recent_author_posts where recent_author_posts.user_id = posts.user_id and recent_author_posts.created_at >= datetime('now', '-1 year'))
  order by posts.created_at desc, posts.id desc
  limit 1
)
left join users post_users on post_users.id = posts.user_id
where users.email_opt_in = 1
  and users.email != ''
  and `+activeUserFilter+`
  and `+activeOrUnstartedUserFilter+`
  and daily_email_sends.user_id is null
order by users.id asc
limit ?`, sentOn, sentOn, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var candidates []DailyEmailCandidate
	for rows.Next() {
		var candidate DailyEmailCandidate
		var post Post
		var postID, postUserID sql.NullInt64
		var postUsername, postWord sql.NullString
		var imageURL sql.NullString
		var focusX, focusY sql.NullFloat64
		var postCreatedAt sql.NullTime
		var postQuiet sql.NullBool
		if err := rows.Scan(
			&candidate.User.ID,
			&candidate.User.Username,
			&candidate.User.Domain,
			&candidate.User.Email,
			&candidate.User.FediverseAcct,
			&candidate.User.EmailOptIn,
			&candidate.User.TimestampPreference,
			&candidate.User.MigrationTarget,
			&candidate.User.SuspendedAt,
			&candidate.User.CreatedAt,
			&postID,
			&postUserID,
			&postUsername,
			&postWord,
			&imageURL,
			&focusX,
			&focusY,
			&postCreatedAt,
			&postQuiet,
			&candidate.SentCount,
			&candidate.PostedOnSend,
		); err != nil {
			return nil, err
		}
		candidate.User.TimestampPreference = normalizeTimestampPreference(candidate.User.TimestampPreference)
		if postID.Valid && postUserID.Valid && postUsername.Valid && postWord.Valid && postCreatedAt.Valid {
			post.ID = postID.Int64
			post.UserID = postUserID.Int64
			post.Username = postUsername.String
			post.Word = postWord.String
			post.ImageURL = imageURL
			post.FocusX = 0.5
			post.FocusY = 0.5
			if focusX.Valid {
				post.FocusX = focusX.Float64
			}
			if focusY.Valid {
				post.FocusY = focusY.Float64
			}
			post.CreatedAt = postCreatedAt.Time
			post.Quiet = postQuiet.Valid && postQuiet.Bool
			candidate.Post = sql.Null[Post]{V: post, Valid: true}
		}
		candidates = append(candidates, candidate)
	}
	return candidates, rows.Err()
}

func (db *DB) DailyPushCandidates(sentOn string, limit int) ([]DailyPushCandidate, error) {
	rows, err := db.Query(`
select `+usersColumns+`,
       posts.id, posts.user_id, post_users.username, posts.word, posts.image_url, posts.image_focus_x, posts.image_focus_y, posts.created_at,
       coalesce((select max(author_posts.created_at) < datetime('now', '-1 year') from posts author_posts where author_posts.user_id = post_users.id), 0),
       (select count(*) from daily_push_sends all_sends where all_sends.user_id = users.id)
from users
join (select distinct user_id from push_subscriptions) subscribed_users on subscribed_users.user_id = users.id
left join daily_push_sends on daily_push_sends.user_id = users.id and daily_push_sends.sent_on = ?
left join posts on posts.id = (
  select posts.id
  from posts
  where (
    posts.user_id in (select followed_user_id from user_follows where follower_user_id = users.id)
    or (
      not exists (select 1 from user_follows where follower_user_id = users.id)
      and posts.user_id != users.id
    )
  )
  and posts.user_id not in (select id from users suspended_authors where suspended_at is not null)
  and exists (select 1 from posts recent_author_posts where recent_author_posts.user_id = posts.user_id and recent_author_posts.created_at >= datetime('now', '-1 year'))
  order by posts.created_at desc, posts.id desc
  limit 1
)
left join users post_users on post_users.id = posts.user_id
where daily_push_sends.user_id is null
  and `+activeUserFilter+`
  and `+activeOrUnstartedUserFilter+`
order by users.id asc
limit ?`, sentOn, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var candidates []DailyPushCandidate
	for rows.Next() {
		var candidate DailyPushCandidate
		var post Post
		var postID, postUserID sql.NullInt64
		var postUsername, postWord sql.NullString
		var imageURL sql.NullString
		var focusX, focusY sql.NullFloat64
		var postCreatedAt sql.NullTime
		var postQuiet sql.NullBool
		if err := rows.Scan(
			&candidate.User.ID,
			&candidate.User.Username,
			&candidate.User.Domain,
			&candidate.User.Email,
			&candidate.User.FediverseAcct,
			&candidate.User.EmailOptIn,
			&candidate.User.TimestampPreference,
			&candidate.User.MigrationTarget,
			&candidate.User.SuspendedAt,
			&candidate.User.CreatedAt,
			&postID,
			&postUserID,
			&postUsername,
			&postWord,
			&imageURL,
			&focusX,
			&focusY,
			&postCreatedAt,
			&postQuiet,
			&candidate.SentCount,
		); err != nil {
			return nil, err
		}
		candidate.User.TimestampPreference = normalizeTimestampPreference(candidate.User.TimestampPreference)
		if postID.Valid && postUserID.Valid && postUsername.Valid && postWord.Valid && postCreatedAt.Valid {
			post.ID = postID.Int64
			post.UserID = postUserID.Int64
			post.Username = postUsername.String
			post.Word = postWord.String
			post.ImageURL = imageURL
			post.FocusX = 0.5
			post.FocusY = 0.5
			if focusX.Valid {
				post.FocusX = focusX.Float64
			}
			if focusY.Valid {
				post.FocusY = focusY.Float64
			}
			post.CreatedAt = postCreatedAt.Time
			post.Quiet = postQuiet.Valid && postQuiet.Bool
			candidate.Post = sql.Null[Post]{V: post, Valid: true}
		}
		candidates = append(candidates, candidate)
	}
	return candidates, rows.Err()
}

func (db *DB) MarkDailyEmailSent(userID int64, sentOn string) error {
	_, err := db.Exec(`insert or ignore into daily_email_sends(user_id, sent_on) values(?, ?)`, userID, sentOn)
	return err
}

func (db *DB) MarkDailyPushSent(userID int64, sentOn string) error {
	_, err := db.Exec(`insert or ignore into daily_push_sends(user_id, sent_on) values(?, ?)`, userID, sentOn)
	return err
}

func (db *DB) PasskeyCredentialsByUser(userID int64) ([]webauthn.Credential, error) {
	rows, err := db.Query(`select credential_json from passkeys where user_id = ? order by created_at asc`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var credentials []webauthn.Credential
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var credential webauthn.Credential
		if err := json.Unmarshal([]byte(raw), &credential); err != nil {
			return nil, err
		}
		credentials = append(credentials, credential)
	}
	return credentials, rows.Err()
}

func (db *DB) SavePasskey(userID int64, name string, credential webauthn.Credential) error {
	raw, err := json.Marshal(credential)
	if err != nil {
		return err
	}
	if strings.TrimSpace(name) == "" {
		name = "passkey"
	}
	_, err = db.Exec(`insert into passkeys(credential_id, user_id, name, credential_json) values(?, ?, ?, ?)`, passkeyID(credential.ID), userID, strings.TrimSpace(name), string(raw))
	return err
}

func (db *DB) UpdatePasskeyCredential(credential webauthn.Credential) error {
	raw, err := json.Marshal(credential)
	if err != nil {
		return err
	}
	_, err = db.Exec(`update passkeys set credential_json = ?, last_used_at = current_timestamp where credential_id = ?`, string(raw), passkeyID(credential.ID))
	return err
}

func (db *DB) UserByPasskeyID(rawID []byte) (User, error) {
	var user User
	err := scanUser(db.QueryRow(`
select `+usersColumns+`
from passkeys join users on users.id = passkeys.user_id
where passkeys.credential_id = ? and `+activeUserFilter, passkeyID(rawID)), &user)
	return user, err
}

func (db *DB) PasskeyCount(userID int64) (int, error) {
	var count int
	err := db.QueryRow(`select count(*) from passkeys where user_id = ?`, userID).Scan(&count)
	return count, err
}

func (db *DB) CreateWebAuthnSession(id string, userID sql.NullInt64, kind string, data []byte, expiresAt time.Time) error {
	_, err := db.Exec(`insert into webauthn_sessions(id, user_id, kind, data, expires_at) values(?, ?, ?, ?, ?)`, id, userID, kind, string(data), expiresAt.UTC())
	return err
}

func (db *DB) UseWebAuthnSession(id, kind string) (WebAuthnSession, error) {
	tx, err := db.Begin()
	if err != nil {
		return WebAuthnSession{}, err
	}
	defer tx.Rollback()

	var session WebAuthnSession
	err = tx.QueryRow(`select id, user_id, kind, data, expires_at from webauthn_sessions where id = ? and kind = ? and expires_at > current_timestamp`, id, kind).
		Scan(&session.ID, &session.UserID, &session.Kind, &session.Data, &session.ExpiresAt)
	if err != nil {
		return WebAuthnSession{}, err
	}
	if _, err := tx.Exec(`delete from webauthn_sessions where id = ?`, id); err != nil {
		return WebAuthnSession{}, err
	}
	return session, tx.Commit()
}

func passkeyID(rawID []byte) string {
	return base64.RawURLEncoding.EncodeToString(rawID)
}

func (db *DB) CreatePost(userID int64, value string, imageURL *string) (Post, error) {
	return db.CreatePostWithFocus(userID, value, imageURL, 0.5, 0.5)
}

func (db *DB) CreatePostWithFocus(userID int64, value string, imageURL *string, focusX, focusY float64) (Post, error) {
	normalized, err := word.Normalize(value)
	if err != nil {
		return Post{}, err
	}
	var nullable sql.NullString
	if imageURL != nil && *imageURL != "" {
		nullable = sql.NullString{String: *imageURL, Valid: true}
	}
	res, err := db.Exec(`insert into posts(user_id, word, image_url, image_focus_x, image_focus_y) values(?, ?, ?, ?, ?)`, userID, normalized, nullable, clampFocus(focusX), clampFocus(focusY))
	if err != nil {
		return Post{}, err
	}
	id, _ := res.LastInsertId()
	return db.PostByID(id)
}

func normalizeTimestampPreference(preference string) string {
	switch preference {
	case "date", "datetime", "smart":
		return preference
	default:
		return "smart"
	}
}

func (db *DB) PostByID(id int64) (Post, error) {
	var post Post
	err := db.QueryRow(`
select posts.id, posts.user_id, users.username, posts.word, posts.image_url, posts.image_focus_x, posts.image_focus_y, posts.created_at,
       coalesce((select max(owner_posts.created_at) < datetime('now', '-1 year') from posts owner_posts where owner_posts.user_id = users.id), 0)
from posts join users on users.id = posts.user_id
where posts.id = ? and `+activeUserFilter, id).
		Scan(&post.ID, &post.UserID, &post.Username, &post.Word, &post.ImageURL, &post.FocusX, &post.FocusY, &post.CreatedAt, &post.Quiet)
	return post, err
}

func (db *DB) PostByUserWord(username, value string) (Post, error) {
	var post Post
	err := db.QueryRow(`
select posts.id, posts.user_id, users.username, posts.word, posts.image_url, posts.image_focus_x, posts.image_focus_y, posts.created_at,
       coalesce((select max(owner_posts.created_at) < datetime('now', '-1 year') from posts owner_posts where owner_posts.user_id = users.id), 0)
from posts join users on users.id = posts.user_id
where users.username = ? and posts.word = ? and `+activeUserFilter+`
order by posts.created_at desc, posts.id desc
limit 1`, username, value).
		Scan(&post.ID, &post.UserID, &post.Username, &post.Word, &post.ImageURL, &post.FocusX, &post.FocusY, &post.CreatedAt, &post.Quiet)
	return post, err
}

func (db *DB) Firehose(limit int) ([]Post, error) {
	return db.posts(`where 1=1`, limit)
}

func (db *DB) FirehoseBefore(beforeID int64, limit int) ([]Post, error) {
	if beforeID > 0 {
		return db.posts(`where posts.id < ?`, limit, beforeID)
	}
	return db.Firehose(limit)
}

func (db *DB) PostsSince(since time.Time, limit int) ([]Post, error) {
	return db.posts(`where posts.created_at >= ?`, limit, since.UTC())
}

func (db *DB) PostsSinceBefore(since time.Time, beforeID int64, limit int) ([]Post, error) {
	if beforeID > 0 {
		return db.posts(`where posts.created_at >= ? and posts.id < ?`, limit, since.UTC(), beforeID)
	}
	return db.PostsSince(since, limit)
}

func (db *DB) PostsByWord(value string, excludePostID int64, limit int) ([]Post, error) {
	return db.posts(`where posts.word = ? and posts.id != ?`, limit, value, excludePostID)
}

func (db *DB) LatestPostByUser(username string) (Post, error) {
	posts, err := db.PostsByUser(username, 1)
	if err != nil {
		return Post{}, err
	}
	if len(posts) == 0 {
		return Post{}, sql.ErrNoRows
	}
	return posts[0], nil
}

func (db *DB) CountUsers() (int, error) {
	return db.count(`select count(*) from users`)
}

func (db *DB) CountPosts() (int, error) {
	return db.count(`select count(*) from posts`)
}

func (db *DB) CountPostsSince(since time.Time) (int, error) {
	return db.count(`select count(*) from posts where created_at >= ?`, since.UTC())
}

func (db *DB) PendingActivityPubDeliveryCount() (int, error) {
	return db.count(`select count(*) from activitypub_deliveries where delivered_at is null`)
}

func (db *DB) DueActivityPubDeliveryCount(now time.Time) (int, error) {
	return db.count(`select count(*) from activitypub_deliveries where delivered_at is null and next_at <= ?`, now.UTC())
}

func (db *DB) PostsByUser(username string, limit int) ([]Post, error) {
	return db.posts(`where users.username = ?`, limit, username)
}

// PostsByUserBefore returns one page of a user's words. period limits them to a
// UTC year, month or day (2006, 2006/01, 2006/01/02), beforeID to older ones.
func (db *DB) PostsByUserBefore(username, period string, beforeID int64, limit int) ([]Post, error) {
	return db.posts(
		`where users.username = ? and strftime('%Y/%m/%d', posts.created_at) like ? || '%' and (? = 0 or posts.id < ?)`,
		limit, username, period, beforeID, beforeID)
}

// PostMonths returns the UTC months (2006/01) with words, newest first.
func (db *DB) PostMonths(userID int64) ([]string, error) {
	return db.stringColumn(`select distinct strftime('%Y/%m', created_at) from posts where user_id = ? order by 1 desc`, userID)
}

func (db *DB) AllPostsByUser(username string) ([]Post, error) {
	return db.postsWithoutLimit(`where users.username = ?`, username)
}

// PostsOnThisDay returns the user's words posted on the same calendar
// day (UTC) in earlier years, newest first.
func (db *DB) PostsOnThisDay(userID int64, now time.Time) ([]Post, error) {
	day := now.UTC().Format("01-02")
	year := now.UTC().Format("2006")
	return db.postsWithoutLimit(
		`where posts.user_id = ? and strftime('%m-%d', posts.created_at) = ? and strftime('%Y', posts.created_at) < ?`,
		userID, day, year)
}

// PostDays returns the user's distinct posting days as UTC dates
// (YYYY-MM-DD), newest first, up to limit.
func (db *DB) PostDays(userID int64, limit int) ([]string, error) {
	return db.stringColumn(`select distinct date(created_at) from posts where user_id = ? order by 1 desc limit ?`, userID, limit)
}

func (db *DB) stringColumn(query string, args ...any) ([]string, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

func (db *DB) count(query string, args ...any) (int, error) {
	var count int
	err := db.QueryRow(query, args...).Scan(&count)
	return count, err
}

// posts returns posts of accounts that are not suspended. where starts with
// "where".
func (db *DB) posts(where string, limit int, args ...any) ([]Post, error) {
	args = append(args, limit)
	rows, err := db.Query(fmt.Sprintf(`
select posts.id, posts.user_id, users.username, posts.word, posts.image_url, posts.image_focus_x, posts.image_focus_y, posts.created_at,
       coalesce((select max(owner_posts.created_at) < datetime('now', '-1 year') from posts owner_posts where owner_posts.user_id = users.id), 0)
from posts join users on users.id = posts.user_id
%s and `+activeUserFilter+`
order by posts.created_at desc, posts.id desc
limit ?`, where), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var posts []Post
	for rows.Next() {
		var post Post
		if err := scanPost(rows, &post); err != nil {
			return nil, err
		}
		posts = append(posts, post)
	}
	return posts, rows.Err()
}

func (db *DB) postsWithoutLimit(where string, args ...any) ([]Post, error) {
	rows, err := db.Query(fmt.Sprintf(`
select posts.id, posts.user_id, users.username, posts.word, posts.image_url, posts.image_focus_x, posts.image_focus_y, posts.created_at,
       coalesce((select max(owner_posts.created_at) < datetime('now', '-1 year') from posts owner_posts where owner_posts.user_id = users.id), 0)
from posts join users on users.id = posts.user_id
%s and `+activeUserFilter+`
order by posts.created_at desc, posts.id desc`, where), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var posts []Post
	for rows.Next() {
		var post Post
		if err := scanPost(rows, &post); err != nil {
			return nil, err
		}
		posts = append(posts, post)
	}
	return posts, rows.Err()
}

func clampFocus(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}
