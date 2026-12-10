"""Private DeckLab conversation history and live tool receipts."""
from base64 import b64decode
import contextlib
import functools
import json
import os
from pathlib import Path
import re
import sqlite3
import time

IDENTIFIER = re.compile(r'[0-9a-f]{32}')
FRAME_IDENTIFIER = re.compile(r'[a-zA-Z0-9_-]{1,64}')
PNG = b'\x89PNG\r\n\x1a\n'
PAGE_SIZE = 40
STALE_AFTER_MS = 240_000
# The longest worker turn has 44 messages. A successful input can record
# four events, including its automatic screenshot.
MAX_TURN_EVENTS = 192
MAX_TURN_ANSWER = 16000


class ChatError(ValueError):
    def __init__(self, message, status=409):
        super().__init__(message)
        self.status = status


def now_ms():
    return time.time_ns() // 1_000_000


def checked_id(value):
    if not isinstance(value, str) or not IDENTIFIER.fullmatch(value):
        raise ChatError('无效的会话或消息编号', 400)
    return value


def turn_state(row, current):
    state = row['state']
    return 'interrupted' if state == 'running' and row['started'] < current - STALE_AFTER_MS else state


class Chats:
    def __init__(self, path):
        self.path = Path(path)
        try:
            descriptor = os.open(self.path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        except FileExistsError:
            pass
        else:
            os.close(descriptor)
        with self.connect() as db:
            db.executescript("""
                CREATE TABLE IF NOT EXISTS chats (
                    id TEXT PRIMARY KEY, source TEXT NOT NULL, target TEXT NOT NULL, board TEXT NOT NULL,
                    title TEXT NOT NULL, updated INTEGER NOT NULL, last_turn TEXT NOT NULL,
                    principal TEXT NOT NULL DEFAULT 'web', principal_name TEXT NOT NULL DEFAULT '');
                CREATE INDEX IF NOT EXISTS chats_order ON chats(updated DESC, id DESC);
                CREATE TABLE IF NOT EXISTS turns (
                    id TEXT PRIMARY KEY, chat_id TEXT NOT NULL REFERENCES chats(id), started INTEGER NOT NULL,
                    state TEXT NOT NULL, message TEXT NOT NULL, answer TEXT, completed INTEGER,
                    desktop_closed INTEGER, verdict TEXT, events TEXT NOT NULL DEFAULT '[]',
                    request_fingerprint TEXT NOT NULL DEFAULT '');
                CREATE INDEX IF NOT EXISTS turns_order ON turns(chat_id, started, id);
                CREATE TABLE IF NOT EXISTS replay_frames (
                    turn_id TEXT NOT NULL REFERENCES turns(id) ON DELETE CASCADE,
                    frame_id TEXT NOT NULL, png BLOB NOT NULL, PRIMARY KEY(turn_id, frame_id));
            """)
            db.execute('BEGIN IMMEDIATE')
            if not any(row['name'] == 'request_fingerprint' for row in db.execute('PRAGMA table_info(turns)')):
                db.execute("ALTER TABLE turns ADD COLUMN request_fingerprint TEXT NOT NULL DEFAULT ''")
            # Chats saved before maintainers could use the assistant belong to the owner.
            columns = {row['name'] for row in db.execute('PRAGMA table_info(chats)')}
            if 'principal' not in columns:
                db.execute("ALTER TABLE chats ADD COLUMN principal TEXT NOT NULL DEFAULT 'web'")
            if 'principal_name' not in columns:
                db.execute("ALTER TABLE chats ADD COLUMN principal_name TEXT NOT NULL DEFAULT ''")

    @contextlib.contextmanager
    def connect(self):
        with contextlib.closing(sqlite3.connect(self.path, timeout=5)) as db:
            db.row_factory = sqlite3.Row
            db.execute('PRAGMA foreign_keys=ON')
            with db:
                yield db

    def begin(self, chat_id, turn_id, source, target, board, message, *, title=None, request_fingerprint='',
              principal='web', principal_name=''):
        """Start or replay a turn; only the chat's original principal may add to it."""
        checked_id(chat_id)
        checked_id(turn_id)
        now = now_ms()
        with self.connect() as db:
            db.execute('BEGIN IMMEDIATE')
            chat = db.execute('SELECT * FROM chats WHERE id=?', (chat_id,)).fetchone()
            if chat is not None and chat['principal'] != principal:
                raise ChatError('会话属于其他使用者，请新建会话', 403)
            if chat is not None and (chat['source'] != source or source not in ('web', 'visual')
                                     or chat['board'] != board):
                raise ChatError('会话与当前设备或来源不匹配，请新建会话')
            existing = db.execute('SELECT * FROM turns WHERE id=?', (turn_id,)).fetchone()
            if existing:
                if (existing['chat_id'] != chat_id or existing['message'] != message
                        or existing['request_fingerprint'] != request_fingerprint):
                    raise ChatError('消息编号已用于其他请求')
                return self.public_turn(existing, now), []
            history = []
            if chat is None:
                title = ' '.join((title or message).split())[:80]
                db.execute('INSERT INTO chats(id,source,target,board,title,updated,last_turn,principal,principal_name) '
                           'VALUES (?,?,?,?,?,?,?,?,?)',
                           (chat_id, source, target, board, title, now, turn_id, principal, principal_name[:64]))
            else:
                active = db.execute('SELECT state, started FROM turns WHERE id=?', (chat['last_turn'],)).fetchone()
                if turn_state(active, now) == 'running':
                    raise ChatError('此会话有正在执行的消息')
                if source == 'web':
                    history = db.execute("""
                        SELECT message,answer FROM turns WHERE chat_id=? AND state='completed'
                        ORDER BY started DESC, id DESC LIMIT 6
                        """, (chat_id,)).fetchall()
                db.execute('UPDATE chats SET updated=?, last_turn=? WHERE id=?', (now, turn_id, chat_id))
            db.execute("""INSERT INTO turns(id,chat_id,started,state,message,request_fingerprint)
                          VALUES (?,?,?,'running',?,?)""", (turn_id, chat_id, now, message, request_fingerprint))
        context = []
        for row in reversed(history):
            context.extend(({'role': 'user', 'content': row['message']},
                            {'role': 'assistant', 'content': (row['answer'] or '')[:2400]}))
        return None, context

    def event(self, turn_id, event):
        with self.connect() as db:
            row = db.execute("SELECT events FROM turns WHERE id=? AND state='running'", (turn_id,)).fetchone()
            if row:
                events = json.loads(row['events'])
                if len(events) < MAX_TURN_EVENTS:
                    events.append({**event, 'at': now_ms()})
                    db.execute('UPDATE turns SET events=? WHERE id=?', (json.dumps(events, ensure_ascii=False), turn_id))

    def save_frame(self, turn_id, frame, image):
        frame_id = frame.get('id')
        if (not isinstance(frame_id, str) or not FRAME_IDENTIFIER.fullmatch(frame_id)
                or not isinstance(image, str) or len(image) > 6 * 1024 * 1024):
            return False
        try:
            png = b64decode(image, validate=True)
            if not png.startswith(PNG):
                return False
            with self.connect() as db:
                result = db.execute("""
                    INSERT OR IGNORE INTO replay_frames(turn_id,frame_id,png)
                    SELECT id,?,? FROM turns WHERE id=? AND state='running'
                    AND COALESCE((SELECT SUM(length(png)) FROM replay_frames WHERE turn_id=turns.id),0) + ? <= ?
                    """, (frame_id, png, turn_id, len(png), 24 * 1024 * 1024))
                if result.rowcount == 1:
                    return True
                return db.execute('SELECT 1 FROM replay_frames WHERE turn_id=? AND frame_id=?',
                                  (turn_id, frame_id)).fetchone() is not None
        except (ValueError, OSError, sqlite3.Error):
            return False

    def frame(self, chat_id, turn_id, frame_id, principal=None):
        if not isinstance(frame_id, str) or not FRAME_IDENTIFIER.fullmatch(frame_id):
            raise ChatError('找不到回放截图', 404)
        with self.connect() as db:
            row = db.execute("""
                SELECT f.png FROM replay_frames f JOIN turns t ON t.id=f.turn_id JOIN chats c ON c.id=t.chat_id
                WHERE t.chat_id=? AND t.id=? AND f.frame_id=? AND (? IS NULL OR c.principal=?)
                """, (checked_id(chat_id), checked_id(turn_id), frame_id, principal, principal)).fetchone()
        if row is None:
            raise ChatError('找不到回放截图', 404)
        return row['png']

    def turn(self, chat_id, turn_id):
        _, turn = self.turn_with_source(chat_id, turn_id)
        return turn

    def turn_with_source(self, chat_id, turn_id, principal=None):
        with self.connect() as db:
            row = db.execute("""
                SELECT t.*, c.source FROM turns t JOIN chats c ON c.id=t.chat_id
                WHERE c.id=? AND t.id=? AND (? IS NULL OR c.principal=?)
                """, (checked_id(chat_id), checked_id(turn_id), principal, principal)).fetchone()
        if row is None:
            raise ChatError('找不到执行步骤', 404)
        return row['source'], self.public_turn(row, now_ms())

    def principal(self, *, chat_id=None, turn_id=None):
        """Return who started a chat, found by chat or turn ID, or None."""
        with self.connect() as db:
            if chat_id is not None:
                row = db.execute('SELECT principal FROM chats WHERE id=?', (checked_id(chat_id),)).fetchone()
            else:
                row = db.execute('SELECT c.principal FROM chats c JOIN turns t ON t.chat_id=c.id WHERE t.id=?',
                                 (checked_id(turn_id),)).fetchone()
        return row['principal'] if row else None

    def visual_turn(self, chat_id, turn_id, serial, actor):
        """Read one archived visual turn with the original device grant."""
        with self.connect() as db:
            row = db.execute("""
                SELECT t.* FROM turns t JOIN chats c ON c.id=t.chat_id
                WHERE c.id=? AND t.id=? AND c.source='visual' AND c.board=?
                """, (checked_id(chat_id), checked_id(turn_id), serial + ':' + actor)).fetchone()
        if row is None:
            raise ChatError('找不到图形测试回放', 404)
        return self.public_turn(row, now_ms())

    def partial_answer(self, turn_id, answer):
        with self.connect() as db:
            db.execute("UPDATE turns SET answer=? WHERE id=? AND state='running'",
                       (answer[:MAX_TURN_ANSWER], turn_id))

    def finish(self, turn_id, result, status):
        with self.connect() as db:
            closed = result.get('desktop_cleanup_confirmed')
            db.execute("""
                UPDATE turns SET state=?,answer=?,completed=?,desktop_closed=?,verdict=?
                WHERE id=? AND state='running'""",
                ('completed' if status < 400 else 'failed',
                 str(result.get('answer') or result.get('error') or '')[:MAX_TURN_ANSWER], now_ms(),
                 None if closed is None else int(closed), result.get('verdict'), turn_id))

    @staticmethod
    def public_turn(row, current):
        state = turn_state(row, current)
        return {'id': row['id'], 'message': row['message'], 'answer': row['answer'], 'state': state,
                'started': row['started'], 'completed': row['completed'], 'events': json.loads(row['events']),
                'desktop_cleanup_confirmed': None if row['desktop_closed'] is None else bool(row['desktop_closed']),
                'verdict': row['verdict']}

    def list(self, before='', search='', source='', principal=None):
        now = now_ms()
        values = []
        conditions = []
        if principal is not None:
            values.append(principal)
            conditions.append('c.principal=?')
        if source:
            if source not in ('web', 'visual', 'diagnostics'):
                raise ChatError('无效的会话类型', 400)
            values.append(source)
            conditions.append('c.source=?')
        if search:
            values.append(search[:100])
            conditions.append("instr(lower(c.title || ' ' || c.target),lower(?))>0")
        if before:
            timestamp, separator, chat_id = before.partition(':')
            if not separator or not re.fullmatch(r'[0-9]{1,17}', timestamp):
                raise ChatError('无效的会话列表游标', 400)
            values.extend((int(timestamp), int(timestamp), checked_id(chat_id)))
            conditions.append('(c.updated<? OR (c.updated=? AND c.id<?))')
        where = 'WHERE ' + ' AND '.join(conditions) if conditions else ''
        with self.connect() as db:
            rows = db.execute(f"""
                SELECT c.id,c.title,c.source,c.target,c.updated,c.principal,c.principal_name,t.state,t.started
                FROM chats c JOIN turns t ON t.id=c.last_turn {where}
                ORDER BY c.updated DESC,c.id DESC LIMIT ?""", (*values, PAGE_SIZE + 1)).fetchall()
        visible = [dict(row, state=turn_state(row, now)) for row in rows[:PAGE_SIZE]]
        more = f"{visible[-1]['updated']}:{visible[-1]['id']}" if len(rows) > PAGE_SIZE else ''
        return {'chats': visible, 'next': more}

    def detail(self, chat_id, before='', principal=None):
        now = now_ms()
        values = [checked_id(chat_id)]
        where = ''
        if before:
            checked_id(before)
            where = (' AND (started,id)<(SELECT started,id FROM turns WHERE chat_id=? AND id=?)')
            values.extend((chat_id, before))
        with self.connect() as db:
            chat = db.execute('SELECT id,title,source,target,updated,board,principal,principal_name FROM chats '
                              'WHERE id=? AND (? IS NULL OR principal=?)', (chat_id, principal, principal)).fetchone()
            if chat is None:
                raise ChatError('会话不存在', 404)
            rows = db.execute(f"""SELECT * FROM turns WHERE chat_id=?{where}
                                  ORDER BY started DESC,id DESC LIMIT ?""", (*values, PAGE_SIZE + 1)).fetchall()
        return {'chat': dict(chat), 'turns': [self.public_turn(row, now) for row in reversed(rows[:PAGE_SIZE])],
                'previous': rows[PAGE_SIZE - 1]['id'] if len(rows) > PAGE_SIZE else ''}


@functools.lru_cache(maxsize=1)
def chat_store(base):
    return Chats(Path(base) / 'device-agent-chats.sqlite3')
