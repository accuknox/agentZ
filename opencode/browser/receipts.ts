import { DatabaseSync } from "node:sqlite"
import { join } from "node:path"

// Claim the operation before it can reach the page. A crash leaves an unknown
// outcome, never permission to submit again. No page content or input is stored.
export class Receipts {
  private readonly db
  private readonly claim
  private readonly finish
  private readonly lookup

  constructor(root: string) {
    this.db = new DatabaseSync(join(root, "operations.sqlite"))
    this.db.exec(`
      PRAGMA journal_mode = WAL;
      CREATE TABLE IF NOT EXISTS operations (
        id TEXT PRIMARY KEY, completed INTEGER NOT NULL DEFAULT 0
      ) WITHOUT ROWID;
    `)
    this.claim = this.db.prepare("INSERT INTO operations (id) VALUES (?) ON CONFLICT DO NOTHING")
    this.finish = this.db.prepare("UPDATE operations SET completed = 1 WHERE id = ?")
    this.lookup = this.db.prepare("SELECT 1 FROM operations WHERE id = ? AND completed = 1")
  }

  begin(id: string) {
    if (!this.claim.run(id).changes)
      throw new Error("Action already submitted. Check the page before continuing.")
  }

  complete(id: string) {
    this.finish.run(id)
  }

  completed(id: string) {
    return !!this.lookup.get(id)
  }

  close() {
    this.db.close()
  }
}
