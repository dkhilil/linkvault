import { cn } from "@/lib/utils";
import React, { ReactNode } from "react";
import Wordmark from "@/components/Wordmark";

interface Props {
  header?: string;
  text?: string;
  className?: string;
  children: ReactNode;
  "data-testid"?: string;
}

export default function CenteredForm({
  header,
  text,
  children,
  className,
  "data-testid": dataTestId,
}: Props) {
  return (
    <div
      className={cn(
        "relative isolate flex min-h-screen justify-center items-center p-5 overflow-hidden dot-grid",
        className
      )}
      data-testid={dataTestId}
    >
      <div
        className="auth-glow pointer-events-none absolute inset-0 -z-10"
        aria-hidden="true"
      />
      <div className="m-auto flex flex-col gap-6 w-full max-w-lg">
        <Wordmark size={30} className="mx-auto" />
        <div className="flex flex-col gap-4 rounded-lg border border-neutral-content bg-base-200/90 backdrop-blur p-5 sm:p-7 shadow-2xl shadow-black/20">
          {header && (
            <h1 className="font-display text-2xl text-center font-semibold tracking-tight text-balance">
              {header}
            </h1>
          )}
          {text && (
            <p className="max-w-[30rem] w-full mx-auto px-2 text-center text-neutral">
              {text}
            </p>
          )}
          {children}
        </div>
      </div>
    </div>
  );
}
