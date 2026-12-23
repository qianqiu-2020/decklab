import {errorMessage} from '../tasks/client';
import type {SendReceipt, View} from './model';
import type {createSessionClient} from './session-client';

interface Options {
  current(): View | null;
  isCurrent(view: View | null): view is View;
  client: Pick<ReturnType<typeof createSessionClient>, 'send'>;
  prepare(view: View, text: string, paste: boolean): void;
  controlChanged(view: View, receipt: SendReceipt): void;
  loadCommands(): void;
  showStatus(message: string): void;
  showTaskStatus?(ctx: View, message: string, taskId: string): void;
}

export function createTerminalInput(options: Options) {
  const {isCurrent} = options;
  async function flushInput(ctx: View) {
    if (!isCurrent(ctx) || ctx.readonly || ctx.serialStartupPending || ctx.serialSizePending
        || ctx.inputSending || ctx.inputTimer || !ctx.inputQueue.length) return;
    const item = ctx.inputQueue.shift();
    if (!item) return;
    const revision = ctx.inputOwnerRevision;
    ctx.inputSending = true;
    try {
      const receipt = await options.client.send(ctx, item.data);
      if (!isCurrent(ctx)) return;
      if (!receipt.ok) {
        const message = ' 写入失败：' + (errorMessage(receipt.error) || '');
        const id = receipt.blocking_task_id;
        if (options.showTaskStatus && ctx.sid === 'serial' && id && /^[0-9a-f]{24}$/.test(id)) {
          options.showTaskStatus(ctx, message, id);
        } else {
          options.showStatus(message);
        }
        if (receipt.code === 'session-controlled' && revision === ctx.inputOwnerRevision) options.controlChanged(ctx, receipt);
      } else if (receipt.commands_changed === true ||
          (receipt.commands_changed === undefined && /[\r\n]/.test(item.data))) {
        // Only the collector knows whether earlier fragments formed a reusable
        // command. Keep the newline fallback for collectors without this hint.
        options.loadCommands();
      }
    } catch (error) {
      if (isCurrent(ctx)) options.showStatus(' 写入失败：' + (error instanceof Error ? error.message : String(error)));
    } finally {
      ctx.inputSending = false;
      if (isCurrent(ctx)) {
        if (item.slow && ctx.inputQueue.length) {
          // EFI Serial I/O polling in GRUB can lose a bulk write.  Spacing is
          // opt-in and affects only pasted serial bytes, never normal typing.
          ctx.inputTimer = window.setTimeout(() => {
            ctx.inputTimer = 0;
            void flushInput(ctx);
          }, 50);
        } else void flushInput(ctx);
      }
    }
  }

  function send(text: string, ctx?: View | null, slow = false, paste = false) {
    ctx = ctx || options.current();
    if (!isCurrent(ctx)) return;
    if (ctx.readonly) {
      options.showStatus(ctx.kind === 'log' ? ' 当前是只读归档日志' : ' 当前会话由另一客户端控制，可介入后输入');
      return;
    }
    options.prepare(ctx, text, paste);
    clearTimeout(ctx.serialSizeTimer);
    ctx.serialSizeTimer = undefined;
    // Preserve order.  Ordinary keystrokes coalesce during a network round
    // trip; firmware paste deliberately stays one character per write.
    const last = ctx.inputQueue[ctx.inputQueue.length - 1];
    if (!slow && last && !last.slow) last.data += text;
    else ctx.inputQueue.push({ data: text, slow: !!slow });
    void flushInput(ctx);
  }

  return {send, flushInput};
}
