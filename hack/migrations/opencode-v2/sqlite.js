// Run by the agent image's Bun (BUN_BE_BUN=1 opencode sqlite.js DB [QUERY]):
// prints QUERY's rows tab-separated, or runs the SQL script on stdin.
import { Database } from "bun:sqlite"

const [file, query] = process.argv.slice(2)
const db = new Database(file)
db.run("PRAGMA busy_timeout = 10000")
if (query === undefined) db.run(await Bun.stdin.text())
else for (const row of db.query(query).values()) console.log(row.join("\t"))
