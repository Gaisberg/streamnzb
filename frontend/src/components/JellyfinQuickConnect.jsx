import React, { useState } from 'react'
import { Loader2 } from 'lucide-react'
import { apiFetch } from '@/api'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

const post = (path, body) => apiFetch(path, { method: 'POST', body: JSON.stringify(body) })

// JellyfinQuickConnect signs a Jellyfin client in as one stream without it
// typing a credential: the client shows a six-digit code, the admin enters it
// here, checks what the device says it is, and authorizes it. The code travels
// in the request body, never a URL. What the device reports about itself is
// whatever it sent, so it is shown as a hint and rendered as plain text.
export function JellyfinQuickConnect({ stream }) {
  const [code, setCode] = useState('')
  const [request, setRequest] = useState(null)
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState(null)

  const editCode = (value) => {
    setCode(value.replace(/\D/g, '').slice(0, 6))
    setRequest(null)
    setMessage(null)
  }

  const lookup = async () => {
    setBusy(true)
    setMessage(null)
    try {
      setRequest(await post('/api/jellyfin/quick-connect/lookup', { code }))
    } catch (err) {
      setRequest(null)
      setMessage({ type: 'error', text: err.message || 'Could not look up that code' })
    } finally {
      setBusy(false)
    }
  }

  const approve = async () => {
    setBusy(true)
    setMessage(null)
    try {
      await post('/api/jellyfin/quick-connect/approve', { code, request_id: request.request_id, stream })
      setCode('')
      setRequest(null)
      setMessage({ type: 'success', text: `Authorized. The device will sign in as "${stream}".` })
    } catch (err) {
      // A 404 means the request is gone or is no longer the one looked at.
      if (err.status === 404) setRequest(null)
      setMessage({ type: 'error', text: err.message || 'Could not authorize that device' })
    } finally {
      setBusy(false)
    }
  }

  const reported = request?.reported
  const inputId = `jellyfin-quick-connect-${stream}`

  return (
    <div className="space-y-1.5">
      <div className="grid grid-cols-[4.5rem_minmax(0,1fr)] items-center gap-2">
        <Label className="text-xs text-muted-foreground" htmlFor={inputId}>Code</Label>
        <div className="flex min-w-0 items-center gap-2">
          <Input
            id={inputId}
            className="h-8 text-xs"
            inputMode="numeric"
            autoComplete="off"
            placeholder="Quick Connect code"
            value={code}
            disabled={busy}
            onChange={(e) => editCode(e.target.value)}
            onKeyDown={(e) => { if (e.key === 'Enter' && code.length === 6 && !request && !busy) lookup() }}
          />
          <Button type="button" variant="outline" size="sm" className="shrink-0" disabled={busy || code.length !== 6 || !!request} onClick={lookup}>
            {busy && !request ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : null}
            Look up
          </Button>
        </div>
      </div>
      {reported ? (
        <div className="space-y-2 rounded-md border border-border/70 bg-background px-3 py-2">
          <div className="space-y-0.5 text-xs">
            <p className="text-muted-foreground">The device reports itself as</p>
            <p className="font-medium break-words">{reported.client || 'an unnamed app'} on {reported.device || 'an unnamed device'}</p>
            <p className="text-muted-foreground break-words">Version {reported.version || 'unknown'} · ID {reported.device_id || 'unknown'}</p>
          </div>
          <div className="flex items-center gap-2">
            <Button type="button" variant="outline" size="sm" disabled={busy} onClick={approve}>
              {busy ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : null}
              Authorize for {stream}
            </Button>
            <Button type="button" variant="ghost" size="sm" disabled={busy} onClick={() => editCode('')}>Cancel</Button>
          </div>
        </div>
      ) : null}
      {message ? (
        <p role={message.type === 'error' ? 'alert' : 'status'} className={`text-xs ${message.type === 'error' ? 'text-destructive' : 'text-success'}`}>{message.text}</p>
      ) : null}
    </div>
  )
}
