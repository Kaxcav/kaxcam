import type { ReactNode } from "react"

import { cn } from "@/lib/utils"
import { Badge } from "@/components/ui/badge"

/**
 * Estado no cabeçalho. O acento verde é reservado a "AO VIVO": é o único lugar da interface em que
 * a cor aparece.
 */
function StatusBadge({
  live,
  className,
  children,
}: {
  live: boolean
  className?: string
  children: ReactNode
}) {
  return (
    <Badge
      variant="outline"
      className={cn(
        "gap-1.5",
        live
          ? "border-live/40 bg-live/10 text-live"
          : "text-muted-foreground",
        className
      )}
    >
      <span
        aria-hidden="true"
        className={cn(
          "size-1.5 shrink-0 rounded-full",
          live ? "animate-pulse bg-live" : "bg-muted-foreground/60"
        )}
      />
      {children}
    </Badge>
  )
}

export { StatusBadge }
