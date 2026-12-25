import { tr, trServer } from "../../i18n/index.ts";
import React, { useState } from "react";
import { useDeferPageUpdate } from "../../engine/pageUpdate.ts";
import { downloadSystemBackup } from "../../engine/api/gatewayActionsApi";
import { IconDownload as Download } from "../v5/KubaiIcons";
import { CenteredModal, ModalHeader } from "../v5/primitives/ModalPrimitives";
import { errorText } from "../tools/toolsApi";

interface SystemBackupActionProps {
  label: string;
  onSuccess: () => void;
}

export function SystemBackupAction({ label, onSuccess }: SystemBackupActionProps) {
  const [open, setOpen] = useState(false);
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useDeferPageUpdate(open || busy);

  const closeModal = () => {
    if (busy) return;
    setOpen(false);
    setPassword("");
    setError(null);
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setError(null);
    if (!password) {
      setError(tr("请输入当前管理密码以确认操作"));
      return;
    }
    setBusy(true);
    try {
      const { filename, blob } = await downloadSystemBackup(password);
      const url = URL.createObjectURL(blob);
      const link = document.createElement("a");
      link.href = url;
      link.download = filename;
      document.body.appendChild(link);
      link.click();
      link.remove();
      window.setTimeout(() => URL.revokeObjectURL(url), 1000);
      setOpen(false);
      setPassword("");
      setError(null);
      onSuccess();
    } catch (err) {
      setError(trServer(errorText(err)));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <button
        type="button"
        onClick={() => {
          setError(null);
          setPassword("");
          setOpen(true);
        }}
        className="u5-btn u5-btn-secondary"
      >
        <Download size={13} />
        {label}
      </button>

      <CenteredModal open={open} onClose={closeModal} maxWidth={420} dismissible={!busy}>
        <ModalHeader title={label} onClose={closeModal} />
        <form onSubmit={(e) => void handleSubmit(e)} className="flex flex-col gap-3 px-5 pb-5">
          <div className="text-[length:var(--u5-fs-sm)] leading-relaxed text-[var(--u5-ink-2)]">
            {tr("输入当前管理密码以确认导出配置备份")}
          </div>
          <label className="flex flex-col gap-1">
            <span className="text-[length:var(--u5-fs-xs)] text-[var(--u5-ink-3)]">{tr("当前管理密码")}</span>
            <input
              type="password"
              autoComplete="current-password"
              className="u5-input w-full"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              disabled={busy}
            />
          </label>
          {error && (
            <div role="alert" className="text-[length:var(--u5-fs-sm)] text-[var(--u5-bad)]">
              {error}
            </div>
          )}
          <div className="mt-1 flex items-center justify-end gap-2">
            <button type="button" onClick={closeModal} disabled={busy} className="u5-btn u5-btn-secondary">
              {tr("取消")}
            </button>
            <button type="submit" disabled={busy} className="u5-btn u5-btn-primary">
              {busy ? tr("导出中…") : tr("确认导出")}
            </button>
          </div>
        </form>
      </CenteredModal>
    </>
  );
}
