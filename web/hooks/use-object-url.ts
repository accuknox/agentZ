"use client"

import { useEffect, useState } from "react"

type ObjectURL = {
  blob: Blob
  value: string
}

export function useObjectURL(blob: Blob | null | undefined) {
  const [url, setURL] = useState<ObjectURL>()

  useEffect(() => {
    if (!blob) return
    const value = URL.createObjectURL(blob)
    // eslint-disable-next-line react-hooks/set-state-in-effect -- This effect owns the URL's lifetime: it creates it and its cleanup revokes it.
    setURL({ blob, value })
    return () => {
      URL.revokeObjectURL(value)
      setURL(undefined)
    }
  }, [blob])

  if (!url || url.blob !== blob) return undefined
  return url.value
}
