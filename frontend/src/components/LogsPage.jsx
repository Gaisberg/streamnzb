import { useEffect, useRef, useState, memo } from 'react'
import { Card, CardContent } from "@/components/ui/card"
import { PageToolbar } from "@/components/ui/page"
import { ScrollArea } from "@/components/ui/scroll-area"
import { Button } from '@/components/ui/button'
import { Download } from "lucide-react"
import { getApiUrl } from '@/api'
import { cn } from "@/lib/utils"

export const LogsPage = memo(function LogsPage({ logs = [], views }) {
	const scrollAreaRef = useRef(null)
	const stickToBottomRef = useRef(true)
  const [downloadError, setDownloadError] = useState('')
  const [downloading, setDownloading] = useState(false)

	const handleDownloadLogs = async () => {
    if (downloading) return
    setDownloadError('')
    setDownloading(true)
    try {
      // Raw fetch rather than apiFetch: this wants the response as a blob,
      // not parsed JSON. The session cookie authenticates it.
      const response = await fetch(getApiUrl('/api/logs/download'), {
        method: 'GET',
        credentials: 'include',
      })
      if (!response.ok) {
        throw new Error(`Download failed (${response.status})`)
      }
      const blob = await response.blob()
      const objectUrl = window.URL.createObjectURL(blob)
      const link = document.createElement('a')
      link.href = objectUrl
      link.download = 'streamnzb.log'
      document.body.appendChild(link)
      link.click()
      link.remove()
      window.URL.revokeObjectURL(objectUrl)
    } catch (error) {
      setDownloadError(error?.message || 'Failed to download logs')
    } finally {
      setDownloading(false)
    }
	}

	useEffect(() => {
		const viewport = scrollAreaRef.current?.querySelector('[data-radix-scroll-area-viewport]')
		if (!viewport) return

		const updateStickToBottom = () => {
			const distanceFromBottom = viewport.scrollHeight - viewport.clientHeight - viewport.scrollTop
			stickToBottomRef.current = distanceFromBottom <= 48
		}

		updateStickToBottom()
		viewport.addEventListener('scroll', updateStickToBottom)
		return () => viewport.removeEventListener('scroll', updateStickToBottom)
	}, [])

	useEffect(() => {
		const viewport = scrollAreaRef.current?.querySelector('[data-radix-scroll-area-viewport]')
		if (!viewport || !stickToBottomRef.current) return
		viewport.scrollTop = viewport.scrollHeight
	}, [logs.length])

  return (
    <>
      <PageToolbar
        actions={
          <Button type="button" variant="outline" size="sm" onClick={handleDownloadLogs} disabled={downloading}>
            <Download className="size-4" />
            {downloading ? 'Downloading...' : 'Download logs'}
          </Button>
        }
      >
        {views}
      </PageToolbar>
      {downloadError ? <p className="text-sm text-destructive">{downloadError}</p> : null}
      <Card className="flex flex-col overflow-hidden flex-1 min-h-0">
        <CardContent className="flex flex-1 min-h-0 flex-col overflow-hidden pt-4 md:pt-6">
	          <div className="flex flex-1 min-h-0 overflow-hidden rounded-lg border border-border/60 bg-muted/30">
	            <ScrollArea ref={scrollAreaRef} className="flex-1 min-h-0 px-4 py-4">
            <div className="font-mono text-xs space-y-1 pr-4">
              {logs.length === 0 && (
                <div className="text-muted-foreground italic py-4">Waiting for logs...</div>
              )}
              {logs.map((log, i) => (
                <div
                  key={i}
                  className={cn(
                    "whitespace-pre-wrap break-all border-b border-border/40 pb-0.5 mb-0.5 last:border-0",
                    "text-foreground"
                  )}
                >
                  {log}
                </div>
              ))}
            </div>
          </ScrollArea>
            </div>
        </CardContent>
      </Card>
    </>
  )
})
