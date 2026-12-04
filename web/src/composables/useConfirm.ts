import { useDialog } from 'naive-ui'
import { h } from 'vue'

export interface ConfirmOptions {
  /** Short title shown in the dialog header. */
  title: string
  /** Body copy explaining exactly what will happen. */
  content: string
  /** Label of the confirming button. Defaults to 确认. */
  positiveText?: string
  /** Label of the cancelling button. Defaults to 取消. */
  negativeText?: string
  /** Visual severity. Catastrophic actions use 'error'. */
  type?: 'warning' | 'error'
}

/**
 * Two-tier confirmation, per the refactor contract:
 *  - ordinary deletes use <n-popconfirm> inline in the template;
 *  - catastrophic, irreversible operations (database overwrite, on-disk file
 *    deletion, media-library removal) go through this dialog.
 *
 * Returns a promise that resolves true only when the user confirms.
 */
export function useConfirm() {
  const dialog = useDialog()

  function confirmAction(opts: ConfirmOptions): Promise<boolean> {
    return new Promise((resolve) => {
      let settled = false
      const done = (value: boolean) => {
        if (settled) return
        settled = true
        resolve(value)
      }
      const d = dialog.warning({
        title: opts.title,
        content: () => h('div', { class: 'text-sm leading-relaxed' }, opts.content),
        positiveText: opts.positiveText ?? '确认',
        negativeText: opts.negativeText ?? '取消',
        type: opts.type ?? 'warning',
        autoFocus: false,
        closable: false,
        maskClosable: false,
        onPositiveClick: () => done(true),
        onNegativeClick: () => done(false),
        onClose: () => done(false),
        onAfterLeave: () => done(false),
      })
      // dialog.warning returns the instance; nothing else to do with it.
      void d
    })
  }

  /** Catastrophic: overwrite the database, delete files from disk, drop a library. */
  function confirmCatastrophic(opts: ConfirmOptions): Promise<boolean> {
    return confirmAction({ ...opts, type: 'error', positiveText: opts.positiveText ?? '确认执行' })
  }

  return { confirmAction, confirmCatastrophic }
}
