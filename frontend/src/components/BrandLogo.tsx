import React from 'react';

const SHUTTLE_PATH =
  'M -40 -43 H 12 C 21 -43 28.5 -37 31 -29 C 26.5 -28 21.5 -27.5 15.5 -27.5 H -27.5 V -1.5 C -27.5 1.8 -24.8 4.2 -21.5 4.2 H 12 C 16.4 4.2 20 7.7 20 12.1 C 20 16.5 16.4 20 12 20 H -24.5 C -34.7 20 -43 11.7 -43 1.5 V -40 C -43 -41.7 -41.7 -43 -40 -43 Z';

export const BrandLogo: React.FC<{ className?: string }> = ({ className = 'w-5 h-5' }) => {
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      viewBox="0 0 128 128"
      fill="none"
      className={className}
      aria-hidden="true"
    >
      <g transform="translate(64 64) rotate(-45) scale(1.02)">
        <path d={SHUTTLE_PATH} fill="var(--text-primary)" opacity="0.92" />
        <g transform="rotate(180)">
          <path d={SHUTTLE_PATH} fill="var(--accent)" opacity="0.9" />
        </g>
      </g>
    </svg>
  );
};
