import { cn } from "@/lib/utils";
import React from "react";

export default function PageHeader({
  title,
  description,
  icon,
  className,
  sm,
}: {
  title: string;
  description?: string;
  icon: string;
  className?: string;
  sm?: boolean;
}) {
  // sm: a section label inside a page; otherwise the page title.
  if (sm)
    return (
      <div className={cn("flex items-center gap-2", className)}>
        <i className={cn("text-primary text-sm leading-none", icon)}></i>
        <p className="eyebrow">{title}</p>
      </div>
    );

  return (
    <div className={cn("flex items-center gap-3", className)}>
      <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-md border border-neutral-content bg-base-200">
        <i className={cn("text-primary text-lg leading-none", icon)}></i>
      </div>
      <div>
        <h1 className="capitalize font-display text-2xl font-semibold tracking-tight leading-tight">
          {title}
        </h1>
        {description && (
          <p className="text-xs sm:text-sm text-neutral">{description}</p>
        )}
      </div>
    </div>
  );
}
