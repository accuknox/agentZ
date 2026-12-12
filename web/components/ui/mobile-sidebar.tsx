import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { useSidebar } from "./sidebar"
export default function MobileSidebar({ children, dir, ...props }: React.ComponentProps<"div">) {
  const { openMobile, setOpenMobile, hideScrollbar } = useSidebar()
  const mobileStyle: React.CSSProperties & { "--sidebar-width": string } = {
    "--sidebar-width": "18rem",
  }

  return (
    <Sheet open={openMobile} onOpenChange={setOpenMobile} {...props}>
      <SheetContent
        dir={dir}
        data-sidebar="sidebar"
        data-slot="sidebar"
        data-mobile="true"
        data-hide-scrollbar={hideScrollbar || undefined}
        className="w-(--sidebar-width) bg-sidebar p-0 text-sidebar-muted-foreground"
        style={mobileStyle}
        side="left"
      >
        <SheetHeader className="sr-only">
          <SheetTitle>Sidebar</SheetTitle>
          <SheetDescription>Use this panel to navigate on mobile.</SheetDescription>
        </SheetHeader>
        <div className="flex h-full w-full flex-col [&_[data-sidebar=header]]:pr-12">
          {children}
        </div>
      </SheetContent>
    </Sheet>
  )
}
