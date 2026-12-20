# Third-party notices

ceph-crush-go is licensed under the Apache License, Version 2.0 (`LICENSE`).
It contains the following material from other projects.

## Ceph straw2 logarithm tables

- Material: the 258 entries of the table `__RH_LH_tbl` and the 256 entries of
  the table `__LL_tbl`.
- Source: Ceph, tag `v20.2.4`, commit
  `7f793731f1b39eb4f465e960113d2363c311b964`, file
  `src/crush/crush_ln_table.h`.
- Copyright: Copyright (C) 2015 Intel Corporation All Rights Reserved.
- License: GNU Lesser General Public License, version 2.1.
- Location in this module: `lnRHLH` and `lnLL` in `crush/ln_tables.go`.
- Reason: the stock straw2 draw is defined by these values. The entries of
  `__LL_tbl` do not follow the definition the source states, and CRUSH straw2
  results depend on every entry, so the values are needed as interoperability
  data. No other code or table is taken from Ceph.

The full text of the GNU Lesser General Public License, version 2.1, is in
`licenses/LGPL-2.1.txt`, copied from `COPYING-LGPL2.1` of the Ceph source
tree at the tag above.
