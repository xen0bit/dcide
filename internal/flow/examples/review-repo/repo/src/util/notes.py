import sqlite3


def add_note(db, text):
    """Keeps a note."""
    db.execute("INSERT INTO notes (body) VALUES (?)", (text,))
    db.commit()


def find_notes(db, word):
    """The notes with a word the user typed in them."""
    return db.execute("SELECT body FROM notes WHERE body LIKE '%" + word + "%'").fetchall()
