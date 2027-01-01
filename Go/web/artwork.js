const paths = {
  replay: 'M3 4v6h6M3.3 10a9 9 0 1 1 1.8 7.7M12 7.6V12l3.3 2',
  receive: 'M12 3v12m-5-5 5 5 5-5M4 20h16',
  personCircle: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0ZM15.4 9a3.4 3.4 0 1 1-6.8 0 3.4 3.4 0 1 1 6.8 0ZM5 19c.9-3 3.3-4.5 7-4.5s6.1 1.5 7 4.5',
  skip: 'M5 5v14l11-7zM19 5v14',
  signature: 'M3 16c3-2 12-10 8-12-3-1-8 15-3 14 2-.4 3-5 5-5 1 0-.3 4 1 4s2-2 3-2 1.5 1 4 1M3 21h18',
  failure: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0ZM12 7v6m0 4h.01',
  retry: 'M20 5v5h-5m5-.5A8.5 8.5 0 1 0 20 15',
  appendText: 'M3 5h18M3 11h12M3 17h8m7-3v7m-3.5-3.5h7',
  tool: 'M20.7 6.5a6.1 6.1 0 0 1-7.9 7.9l-6.6 6.5a2.3 2.3 0 0 1-3.2-3.2l6.5-6.6a6.1 6.1 0 0 1 8-7.9l-4 4 3.3 3.3z',
  clock: 'M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0M12 6.5V12l3.5 2',
  home: 'M4 19a10 10 0 1 1 16 0ZM12 14l4-6M5 14h1m1-5 .7.7M12 6v1m6 7h1M13 14a1 1 0 1 1-2 0 1 1 0 0 1 2 0',
  users:
    'M15 20v-1.6c0-3-2.7-5-6.5-5S2 15.4 2 18.4V20Zm-3-13a3.5 3.5 0 1 1-7 0 3.5 3.5 0 0 1 7 0Zm4-3a3.4 3.4 0 0 1 0 6.6M17 14c3 0 5 2 5 5v1h-4',
  models:
    'M6 5h12a1 1 0 0 1 1 1v12a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1ZM9 9h6v6H9zM8 2v3m4-3v3m4-3v3M8 19v3m4-3v3m4-3v3M2 8h3m-3 4h3m-3 4h3M19 8h3m-3 4h3m-3 4h3',
  records:
    'M5 3h14a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2M7 8h.1M7 12h.1M7 16h.1M10 8h7M10 12h7M10 16h7',
  settings:
    'M9.6 2h4.8l.5 2.6 2 .9 2.4-1.2 2.4 4.1-2.1 1.8v3.5l2.1 1.8-2.4 4.2-2.4-1.2-2 .9-.5 2.6H9.6l-.5-2.6-2-.9-2.4 1.2-2.4-4.2 2.1-1.8v-3.5L2.3 8.4l2.4-4.1 2 .9zM15.5 12a3.5 3.5 0 1 1-7 0 3.5 3.5 0 0 1 7 0Z',
  copy: 'M9 8h10a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H9a2 2 0 0 1-2-2V10a2 2 0 0 1 2-2ZM3 16H2V4a2 2 0 0 1 2-2h10a2 2 0 0 1 2 2v1',
  plus: 'M12 4v16M4 12h16',
  right: 'M9 5l7 7-7 7',
  back: 'M15 5l-7 7 7 7',
  // Leave more room between the open ends of the chevron and the circular rim.
  navBack: 'M14.5 5l-7 7 7 7',
  close: 'M6 6l12 12M18 6 6 18',
  eye: 'M2 12Q12 -3 22 12Q12 27 2 12ZM15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z',
  hidden: 'M3 3l18 18M6 6Q3 8 2 12q6 9 14 6M9 5Q17 3 22 12l-3 4M10 10a3 3 0 0 0 4 4',
  more: 'M5 12h.2M12 12h.2M19 12h.2',
  refresh: 'M20 5v5h-5M4 19v-5h5M19 9a7.5 7.5 0 0 0-14-1M5 15a7.5 7.5 0 0 0 14 1',
  server: 'M4 3h16a1 1 0 0 1 1 1v5H3V4a1 1 0 0 1 1-1ZM3 14h18v6H3zM6 6h1m-1 11h1',
  chart: 'M4 20v-6m8 6V4m8 16V9',
  key: 'M21 8a6 6 0 1 0-11.4 2.5L2 18v4h4v-3h3v-3l3-3A6 6 0 0 0 21 8ZM16 7h1',
  bolt: 'M14 2 4 14h7l-1 8 10-12h-7z',
  check: 'M4 13l5 5L20 6',
  search: 'M16 16l5 5M18 10A8 8 0 1 1 2 10a8 8 0 0 1 16 0',
  warn: 'M12 3 1 21h22zM12 9v5m0 3v.2',
  sun: 'M17 12a5 5 0 1 1-10 0 5 5 0 0 1 10 0ZM12 1v3m0 16v3M1 12h3m16 0h3M4 4l2 2m12 12 2 2M4 20l2-2M18 6l2-2',
  moon: 'M21 14A9 9 0 0 1 10 3a9.3 9.3 0 1 0 11 11Z',
  device: 'M4 3h16a1 1 0 0 1 1 1v12H3V4a1 1 0 0 1 1-1ZM8 21h8m-4-4v4',
  ascending: 'M6 20V4m-4 4 4-4 4 4m3 11h8m-8-6h5m-5-6h2',
  descending: 'M6 4v16m-4-4 4 4 4-4M13 5h8m-8 6h5m-5 6h2',
  sort: 'M8 4 3 9m5-5 5 5M8 4v16m8 0-5-5m5 5 5-5m-5 5V4',
  grip: 'M4 7h16M4 12h16M4 17h16',
  trash: 'M3 6h18M9 6V3h6v3m-10 0 1 15h12l1-15M10 10v7m4-7v7',
  download: 'M12 2v13m-5-5 5 5 5-5M4 15v6h16v-6',
  docs: 'M5 2h10l4 4v16H5ZM9 10h6m-6 4h6m-6 4h4',
  info: 'M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0ZM12 11v6m0-10v.1',
  exit: 'M10 3H4v18h6M9 12h13m-5-5 5 5-5 5',
  pause: 'M22 12a10 10 0 1 1-20 0 10 10 0 1 1 20 0ZM9.7 8v8m4.6-8v8',
  brush: 'M14 4l6 6 2-2-6-6Zm-1 1L4 14l6 6 9-9M4 14l-2 8 8-2',
  terminal: 'M3 4h18v16H3zM6 9l3 3-3 3m6 0h5',
  power: 'M12 2v10M6 5a9 9 0 1 0 12 0',
  filter: 'M3 5h18M6 12h12m-9 7h6',
  arrows: 'M2 7h19l-4-4m4 14H2l4 4',
  pulse: 'M2 12h5l4-9 3 18 4-9h4',
};
const icon = (name, size = 20) =>
  `<svg class="icon" width="${size}" height="${size}" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="${name === 'more' ? 3.8 : 1.9}" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="${paths[name]}"/></svg>`;
const star = (x, y, r, a = 0.36) =>
  `<path transform="translate(${x} ${y}) scale(${r})" fill="var(--gold)" d="M0 -1C0 -${a} ${a} 0 1 0C${a} 0 0 ${a} 0 1C0 ${a} -${a} 0 -1 0C-${a} 0 0 -${a} 0 -1Z"/>`;
// Same three concentric bands and gold flare as GatewayBrandArtwork.swift.
function brand(mark = 'gband') {
  return `<span class="brand" aria-label="GG Gateway"><svg viewBox="${mark === 'compact' ? '14 6 100 100' : '14 6 355 122'}" overflow="visible"  aria-hidden="true"><g transform="translate(-2 2)"><path id="${mark}-shape" fill="var(--band1)" d="M84.15 35.85A5.2 5.2 0 0 0 83.56 27.98A39.75 39.75 0 1 0 99.63 63.11A5.2 5.2 0 0 0 94.44 57.5L75.8 57.5A2.8 2.8 0 0 0 73 60.25A13 13 0 1 1 67.42 49.32A2.8 2.8 0 0 0 71 49Z"/><clipPath id="${mark}"><use href="#${mark}-shape"/></clipPath><g clip-path="url(#${mark})"><circle cx="60" cy="60" r="29.5" fill="var(--band2)"/><circle cx="60" cy="60" r="20.5" fill="var(--band3)"/><path d="M60 56.5h42V65H60z" fill="var(--band1)"/></g></g>${star(96, 24, 13.5)}${mark === 'compact' ? '' : '<g transform="translate(0 100.94072387)" fill="currentColor"><path data-glyph="a" transform="translate(102.9922 0) scale(0.042433966 -0.042433966)" d="M452 -19Q347 -19 263 18Q179 55 130 128Q81 201 81 307Q81 400 117 458Q153 516 213 549Q274 583 349 600Q425 617 504 627Q605 640 664 647Q723 654 749 671Q775 687 775 727V736Q775 795 749 839Q722 883 671 908Q620 933 547 933Q474 933 419 909Q364 885 331 845Q298 805 290 757L107 773Q122 872 182 943Q242 1014 336 1053Q430 1092 547 1092Q631 1092 706 1070Q780 1048 837 1003Q894 959 926 891Q959 822 959 730V0H777V151H771Q751 111 712 72Q673 33 610 7Q546 -19 452 -19ZM484 140Q583 140 648 177Q713 214 744 273Q775 332 775 400V536Q765 526 736 517Q707 509 668 501Q628 494 584 487Q541 481 502 476Q441 468 387 448Q334 429 301 394Q268 359 268 299Q268 249 295 214Q321 178 370 159Q418 140 484 140Z"/><path data-glyph="t" transform="translate(145.1370 0) scale(0.042433966 -0.042433966)" d="M601 1073V917H17V1073ZM198 1355H383V272Q383 208 410 181Q436 154 502 154Q523 154 551 155Q578 157 600 158L610 2Q583 -1 549 -3Q515 -4 485 -4Q343 -4 270 61Q198 126 198 252Z"/><path data-glyph="e" transform="translate(171.1883 0) scale(0.042433966 -0.042433966)" d="M582 -24Q425 -24 312 47Q200 118 139 244Q79 370 79 533Q79 697 141 824Q203 950 313 1022Q424 1094 568 1094Q673 1094 762 1057Q851 1020 916 948Q982 877 1018 774Q1054 671 1054 539V482H179V634H954L872 582Q872 688 835 767Q799 846 731 890Q663 933 569 933Q475 933 406 889Q338 845 300 768Q263 690 263 590V505Q263 394 301 312Q339 229 411 184Q483 138 583 138Q654 138 709 160Q764 182 801 222Q838 262 855 316L1036 302Q1015 205 951 132Q888 59 793 17Q699 -24 582 -24Z"/><path data-glyph="w" transform="translate(216.6021 0) scale(0.042433966 -0.042433966)" d="M369 0 39 1073H233L363 611Q393 506 423 389Q452 272 481 149H454Q483 270 513 387Q542 504 572 611L703 1073H887L1016 611Q1046 505 1075 388Q1104 271 1133 149H1104Q1134 271 1164 388Q1194 504 1224 611L1356 1073H1551L1220 0H1029L890 481Q870 553 850 628Q831 703 812 779Q793 856 773 931H817Q798 856 778 779Q759 703 739 628Q719 553 698 481L558 0Z"/><path data-glyph="a" transform="translate(281.2777 0) scale(0.042433966 -0.042433966)" d="M452 -19Q347 -19 263 18Q179 55 130 128Q81 201 81 307Q81 400 117 458Q153 516 213 549Q274 583 349 600Q425 617 504 627Q605 640 664 647Q723 654 749 671Q775 687 775 727V736Q775 795 749 839Q722 883 671 908Q620 933 547 933Q474 933 419 909Q364 885 331 845Q298 805 290 757L107 773Q122 872 182 943Q242 1014 336 1053Q430 1092 547 1092Q631 1092 706 1070Q780 1048 837 1003Q894 959 926 891Q959 822 959 730V0H777V151H771Q751 111 712 72Q673 33 610 7Q546 -19 452 -19ZM484 140Q583 140 648 177Q713 214 744 273Q775 332 775 400V536Q765 526 736 517Q707 509 668 501Q628 494 584 487Q541 481 502 476Q441 468 387 448Q334 429 301 394Q268 359 268 299Q268 249 295 214Q321 178 370 159Q418 140 484 140Z"/><path data-glyph="y" transform="translate(320.2541 0) scale(0.042433966 -0.042433966)" d="M135 -414 148 -255 231 -256Q271 -260 301 -249Q332 -237 357 -207Q381 -177 400 -123L448 5L35 1073H235L460 458Q492 373 519 289Q545 204 571 120H518Q544 204 571 289Q598 374 629 458L853 1073H1050L564 -185Q534 -262 490 -314Q445 -367 386 -393Q327 -420 255 -420Q221 -420 190 -418Q160 -416 135 -414Z"/></g>'}</svg></span>`;
}
function power(running, starting) {
  // The Go server publishes its start time before account preparation finishes.
  const phase = starting ? 'waiting' : running ? 'stop' : 'start';
  const label = starting ? '取消启动' : running ? '停止服务' : '启动服务';
  const frame = phase === 'start'
    ? '<path d="M38.3 1.2H15.7A14.5 14.5 0 0 0 1.2 15.7V38.3A14.5 14.5 0 0 0 15.7 52.8H38.3A14.5 14.5 0 0 0 52.8 38.3V15.7"/>'
    : `<rect x="1.2" y="1.2" width="51.6" height="51.6" rx="14.5"${starting ? ' stroke-dasharray="10 6"' : ''}/>`;
  const glyph = starting
    ? '<path d="M18.05 18.05L35.95 35.95M35.95 18.05L18.05 35.95" stroke="currentColor" stroke-width="3.6" stroke-linecap="round"/>'
    : running
      ? '<rect x="16.25" y="16.25" width="21.5" height="21.5" rx="5.4" fill="currentColor"/>'
      : '<path d="M18.03 18.1A3 3 0 0 1 22.56 15.52L37.51 24.42A3 3 0 0 1 37.51 29.58L22.56 38.48A3 3 0 0 1 18.03 35.9Z" fill="currentColor"/>' +
        star(50.6, 3.4, 7.4, 0.32);
  return `<button class="power ${phase}" data-action="${phase === 'start' ? 'start' : 'stop'}" aria-label="${label}" title="${label}">
    <svg viewBox="0 0 54 54" overflow="visible" aria-hidden="true">
      <g fill="none" stroke="var(--power-rim)" stroke-width="2.2" stroke-linecap="round">${frame}</g>
      <rect x="5" y="5" width="44" height="44" rx="11" fill="var(--power-pad)"/>
      ${glyph}
    </svg>
  </button>`;
}

Object.assign(paths, {
  chevrons: 'M6.5 9 12 3.5 17.5 9M6.5 15 12 20.5 17.5 15',
  usageBars: 'M2 12a1 1 0 0 1 1-1h2a1 1 0 0 1 1 1v9H2zM10 7a1 1 0 0 1 1-1h2a1 1 0 0 1 1 1v14h-4zM18 3a1 1 0 0 1 1-1h2a1 1 0 0 1 1 1v18h-4z',
  paintBrush: 'm7 11 8-8a2 2 0 0 1 3 0l3 3a2 2 0 0 1 0 3l-8 8-2-2-4 5a2 2 0 0 1-3-3l5-4zM10 8l6 6',
  importData: 'M12 3v12m-5-5 5 5 5-5M4 13v5a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-5',
  up: 'M5 15l7-7 7 7',
  down: 'M5 9l7 7 7-7',
  expand: 'M9 4H4v5m11-5h5v5M4 15v5h5m6 0h5v-5',
  arrange: 'M4 8h16M4 12h16M4 16h16',
});
Object.assign(paths, {
  dotsGrip: 'M9 5h.2M15 5h.2M9 12h.2M15 12h.2M9 19h.2M15 19h.2',
  edit: 'M13 6l5 5M4 20l5-1L21 7l-4-4L5 15z',
  columns: 'M3 4h18v16H3zM12 4v16',
});
