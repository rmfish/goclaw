import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import { Button } from "@/components/ui/button";
import { DialogFooter } from "@/components/ui/dialog";
import { useWeChatQrLogin } from "./use-wechat-qr-login";
import type { WizardAuthStepProps } from "../channel-wizard-registry";

export function WeChatAuthStep({ instanceId, onComplete, onSkip }: WizardAuthStepProps) {
  const { t } = useTranslation("channels");
  const { qrPng, status, errorMsg, loading, start, retry, reset } = useWeChatQrLogin(instanceId);

  useEffect(() => {
    start();
    return () => reset();
  }, [start, reset]);

  useEffect(() => {
    if (status === "done") onComplete();
  }, [status, onComplete]);

  return (
    <>
      <div className="flex flex-col items-center gap-4 py-4 min-h-0">
        {status === "done" && (
          <p className="text-sm text-green-600 font-medium">{t("wechat.loginSuccessLoading")}</p>
        )}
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
      <DialogFooter>
        <Button variant="outline" onClick={onSkip} disabled={loading}>
          {t("wechat.skip")}
        </Button>
        {status === "error" && (
          <Button onClick={() => retry()} disabled={loading}>
            {t("wechat.retry")}
          </Button>
        )}
      </DialogFooter>
    </>
  );
}
