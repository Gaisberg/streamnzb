import React from 'react'
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"

export function ConfirmDialog({
  open,
  onOpenChange,
  title = 'Please confirm',
  description = '',
  confirmLabel = 'Confirm',
  cancelLabel = 'Cancel',
  confirmVariant = 'destructive',
  onConfirm,
  confirming = false,
  // An optional second action between Cancel and the confirm button, for a
  // choice between a narrower and a wider version of the same action.
  secondaryLabel = '',
  secondaryVariant = 'outline',
  onSecondary,
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          {description ? <DialogDescription>{description}</DialogDescription> : null}
        </DialogHeader>
        <DialogFooter className="flex-row flex-wrap items-center justify-center gap-2 sm:justify-center sm:space-x-0">
          <Button
            type="button"
            variant="outline"
            className="min-w-28"
            onClick={() => onOpenChange(false)}
            disabled={confirming}
          >
            {cancelLabel}
          </Button>
          {onSecondary ? (
            <Button
              type="button"
              variant={secondaryVariant}
              className="min-w-28"
              onClick={onSecondary}
              disabled={confirming}
            >
              {secondaryLabel}
            </Button>
          ) : null}
          {/* No onConfirm makes it a notice: the dialog explains why the
              action cannot happen and offers only the way out. */}
          {onConfirm ? (
            <Button
              type="button"
              variant={confirmVariant}
              className="min-w-28"
              onClick={onConfirm}
              disabled={confirming}
            >
              {confirmLabel}
            </Button>
          ) : null}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export default ConfirmDialog
