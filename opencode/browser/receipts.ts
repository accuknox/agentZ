import { DatabaseSync } from "node:sqlite"
import { join } from "node:path"

// Claim the operation before it can reach the page. A crash leaves an unknown
// outcome, never permission to submit again. No page content or input is stored.
export class Receipts {
  private readonly db
  private readonly claim
  private readonly finish
  private readonly lookup
  private readonly remove

  constructor(root: string) {
    this.db = new DatabaseSync(join(root, "operations.sqlite"))
    this.db.exec(`
      PRAGMA journal_mode = WAL;
      CREATE TABLE IF NOT EXISTS operations (
        session TEXT NOT NULL, id TEXT NOT NULL, completed INTEGER NOT NULL DEFAULT 0,
        PRIMARY KEY(session, id)
      ) WITHOUT ROWID;
    `)
    this.claim = this.db.prepare(
      "INSERT INTO operations (session, id) VALUES (?, ?) ON CONFLICT DO NOTHING"
    )
    this.finish = this.db.prepare(
      "UPDATE operations SET completed = 1 WHERE session = ? AND id = ?"
    )
    this.remove = this.db.prepare("DELETE FROM operations WHERE session = ?")
    this.lookup = this.db.prepare(
      "SELECT 1 FROM operations WHERE session = ? AND id = ? AND completed = 1"
    )
  }

  begin(session: string, id: string) {
    if (!this.claim.run(session, id).changes)
      throw new Error("Action already submitted. Check the page before continuing.")
  }

  complete(session: string, id: string) {
    this.finish.run(session, id)
  }

  completed(session: string, id: string) {
    return !!this.lookup.get(session, id)
  }

  forget(session: string) {
    this.remove.run(session)
  }

  close() {
    this.db.close()
  }
}
