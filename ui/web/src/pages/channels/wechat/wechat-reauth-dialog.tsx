import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Button } from "@/components/ui/button";
import { useWeChatQrLogin } from "./use-wechat-qr-login";
import type { ReauthDialogProps } from "../channel-wizard-registry";

export function WeChatReauthDialog({
  open,
  onOpenChange,
  instanceId,
  instanceName,
  onSuccess,
}: ReauthDialogProps) {
  const { t } = useTranslation("channels");
  const {
    qrPng, status, errorMsg, loading, start, reset, retry, triggerReauth,
  } = useWeChatQrLogin(instanceId);

  useEffect(() => {
    if (open && status === "idle") start();
  }, [open]);

  useEffect(() => {
    if (!open) reset();
  }, [open, reset]);

  useEffect(() => {
    if (status !== "done") return;
    onSuccess();
    const id = setTimeout(() => onOpenChange(false), 1500);
    return () => clearTimeout(id);
  }, [status, onSuccess, onOpenChange]);

  return (
    <Dialog open={open} onOpenChange={(v) => { if (!loading) onOpenChange(v); }}>
      <DialogContent className="sm:max-w-sm">
        <DialogHeader>
          <DialogTitle>{t("wechat.reauthTitle", { name: instanceName })}</DialogTitle>
          <DialogDescription>{t("wechat.reauthDescription")}</DialogDescription>
        </DialogHeader>

        {status === "connected" && (
          <div className="flex flex-col items-center gap-4 py-2">
            <div className="text-center space-y-2">
              <p className="text-sm text-green-600 font-medium">{t("wechat.alreadyLinked")}</p>
              <p className="text-xs text-muted-foreground">{t("wechat.alreadyLinkedDetail")}</p>
            </div>
            <div className="flex justify-end gap-2 w-full">
              <Button variant="outline" onClick={() => onOpenChange(false)}>{t("wechat.close")}</Button>
              <Button variant="destructive" onClick={triggerReauth} disabled={loading}>{t("wechat.relinkDevice")}</Button>
            </div>
          </div>
        )}

        {status === "done" && (
          <div className="flex flex-col items-center gap-4 py-4">
            <p className="text-sm text-green-600 font-medium">{t("wechat.connectedSuccess")}</p>
          </div>
        )}

        {status !== "connected" && status !== "done" && (
          <>
            <div className="flex flex-col items-center gap-4 py-4 min-h-[200px]">
              {status === "error" && (
                <p className="text-sm text-destructive">{errorMsg}</p>
              )}
              {status === "waiting" && !qrPng && (
                <p className="text-sm text-muted-foreground">{t("wechat.waitingForQr")}</p>
              )}
              {status === "waiting" && qrPng && (
                <>
                  <img
                    src={`data:image/png;base64,${qrPng}`}
                    alt="WeChat QR Code"
                    className="w-52 h-52 border rounded"
                  />
                  <p className="text-xs text-muted-foreground text-center">{t("wechat.scanHint")}</p>
                </>
              )}
              {status === "idle" && (
                <p className="text-sm text-muted-foreground">{t("wechat.initializing")}</p>
              )}
            </div>
            <div className="flex justify-end gap-2">
              <Button variant="outline" onClick={() => onOpenChange(false)}>{t("wechat.close")}</Button>
              {status === "error" && (
                <Button onClick={() => retry()} disabled={loading}>{t("wechat.retry")}</Button>
              )}
            </div>
          </>
        )}
      </DialogContent>
    </Dialog>
  );
}
