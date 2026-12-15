"use client";

import { PropsWithChildren, useState } from "react";

type TooltipWrapperProps = {
  selected?: boolean;
  onClick?: () => void;
  isProfile?: boolean;
  tab?: string;
  showTooltip?: boolean;
};

export default function TooltipWrapper({
  selected = false,
  isProfile = false,
  tab,
  onClick,
  children,
  showTooltip = true,
}: PropsWithChildren<TooltipWrapperProps>) {
  const [isHovering, setIsHovering] = useState(false);

  return (
    <button
      className={`${
        isProfile ? "p-1" : "p-2"
      } flex justify-center items-center ${
        selected ? "bg-[#343535]" : "bg-transparent"
      } hover:bg-[#343535] rounded-full outline-none cursor-pointer relative`}
      onClick={onClick}
      onMouseEnter={() => setIsHovering(true)}
      onMouseLeave={() => setIsHovering(false)}
      aria-label={tab}
      aria-pressed={selected || undefined}
    >
      {children}
      {showTooltip && isHovering && (
        <div
          className={`pointer-events-none absolute left-full ml-3 whitespace-nowrap bg-white text-black text-xs font-semibold py-1 px-2 rounded-full capitalize z-50`}
        >
          {tab}
        </div>
      )}
    </button>
  );
}
