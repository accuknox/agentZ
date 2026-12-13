"use client"

import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from "react"
import Autoplay from "embla-carousel-autoplay"
import { IconMorph } from "@/components/interior/icon-morph"
import { Button } from "@/components/ui/button"
import { Carousel, CarouselContent, CarouselItem, type CarouselApi } from "@/components/ui/carousel"
import { cn } from "@/lib/utils"
import type { AuthSlide } from "./auth-slides"

export function AuthCarousel({ slides }: { slides: AuthSlide[] }) {
  const [api, setApi] = useState<CarouselApi>()
  const [paused, setPaused] = useState(false)
  const [hovered, setHovered] = useState(false)
  const playButton = useRef<HTMLButtonElement>(null)
  const [autoplay] = useState(() => Autoplay({ delay: 4000, playOnInit: false }))

  const current = useSyncExternalStore(
    useCallback(
      (notify) => {
        if (!api) return () => {}
        const stop = () => setPaused(true)
        api.on("select", notify).on("reInit", notify).on("pointerDown", stop)
        return () => {
          api.off("select", notify).off("reInit", notify).off("pointerDown", stop)
        }
      },
      [api]
    ),
    () => api?.selectedScrollSnap() ?? 0,
    () => 0
  )

  useEffect(() => {
    if (!api) return

    const reducedMotion = window.matchMedia("(prefers-reduced-motion: reduce)")
    const desktop = window.matchMedia("(min-width: 1024px)")
    function syncPlayback() {
      if (paused || hovered || reducedMotion.matches || !desktop.matches || document.hidden) {
        autoplay.stop()
        return
      }
      autoplay.play()
    }
    syncPlayback()
    api.on("reInit", syncPlayback)
    reducedMotion.addEventListener("change", syncPlayback)
    desktop.addEventListener("change", syncPlayback)
    document.addEventListener("visibilitychange", syncPlayback)
    return () => {
      autoplay.stop()
      api.off("reInit", syncPlayback)
      reducedMotion.removeEventListener("change", syncPlayback)
      desktop.removeEventListener("change", syncPlayback)
      document.removeEventListener("visibilitychange", syncPlayback)
    }
  }, [api, autoplay, hovered, paused])

  return (
    <Carousel
      setApi={setApi}
      plugins={[autoplay]}
      opts={{ loop: true, breakpoints: { "(prefers-reduced-motion: reduce)": { duration: 0 } } }}
      aria-label="What you can do with AgentZ"
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      onFocusCapture={(event) => {
        if (event.nativeEvent.target !== playButton.current) setPaused(true)
      }}
      onKeyDown={(event) => {
        if (event.key === "ArrowLeft" || event.key === "ArrowRight") setPaused(true)
      }}
    >
      <CarouselContent className="ml-0">
        {slides.map((slide, index) => (
          <CarouselItem
            key={slide.title}
            className="pl-0"
            aria-hidden={current !== index}
            aria-label={`${index + 1} of ${slides.length}: ${slide.title}`}
          >
            <svg
              role="img"
              aria-label={slide.alt}
              viewBox="0 0 528 440"
              className="mx-auto block h-auto w-full max-w-[max(0px,calc((100svh-19rem)*1.2))] overflow-visible"
            >
              <foreignObject width="528" height="440" overflow="visible">
                <div aria-hidden="true" inert className="relative size-full select-none">
                  <span className="absolute top-[7%] right-[18%] h-5 w-3 -rotate-30 rounded-full bg-chart-3/40" />
                  <span className="absolute top-[43%] right-[4%] size-3 rounded-full bg-chart-1/35" />
                  <span className="absolute bottom-[9%] left-[8%] h-2 w-5 rotate-35 rounded-full bg-chart-5/30" />
                  {slide.artwork}
                </div>
              </foreignObject>
            </svg>
            <div className="mx-auto mt-4 flex max-w-sm flex-col gap-3 px-4 text-center">
              <h2 className="text-xl font-medium tracking-tight">{slide.title}</h2>
              <p className="min-h-10 text-sm text-pretty text-muted-foreground">
                {slide.description}
              </p>
            </div>
          </CarouselItem>
        ))}
      </CarouselContent>
      <div className="mt-7 flex items-center justify-center gap-3">
        <div className="flex items-center" aria-label="Choose a slide">
          {slides.map((slide, index) => (
            <Button
              key={slide.title}
              variant="plain"
              size="icon"
              aria-label={`Show slide ${index + 1}: ${slide.title}`}
              aria-current={current === index ? "true" : undefined}
              onClick={() => {
                setPaused(true)
                api?.scrollTo(index)
              }}
            >
              <span
                className={cn(
                  "h-1.5 rounded-full bg-current transition-[width,color] motion-reduce:transition-none",
                  current === index ? "w-6" : "w-1.5 text-muted-foreground"
                )}
              />
            </Button>
          ))}
        </div>
        <Button
          ref={playButton}
          variant="plain"
          size="icon"
          className="motion-reduce:hidden"
          aria-label={paused ? "Play slideshow" : "Pause slideshow"}
          onClick={() => setPaused(!paused)}
        >
          <IconMorph preset="playback" active={!paused} />
        </Button>
      </div>
    </Carousel>
  )
}
