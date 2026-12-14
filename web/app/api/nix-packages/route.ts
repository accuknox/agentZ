import { searchNixPackages } from "@/data/nixpkgs"
import { getAuthSession } from "@/lib/auth"
export async function GET(request: Request) {
  if (!(await getAuthSession())) return new Response(null, { status: 401 })
  const query = new URL(request.url).searchParams.get("q")?.trim()
  if (!query || query.length < 2 || query.length > 512) return new Response(null, { status: 400 })
  return Response.json(await searchNixPackages(query, request.signal), {
    headers: { "Cache-Control": "private, no-store" },
  })
}
