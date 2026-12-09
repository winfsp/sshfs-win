#!/bin/bash
# Temporary: rebuild the MSI from scratch. Started by build.bat.
cd /cygdrive/c/workspace/sshfs-win || exit 1
LOG=_claude_build/build.log
rm -f _claude_build/done
{
  echo "start $(date)"; git log --oneline -1
  W=/cygdrive/c/tools/wix314
  ls $W | head -50
  if [ -x $W/bin/candle.exe ]; then export WIX='C:\tools\wix314'
  else export WIX='C:\tools\wix314'; export PATH="$W:$PATH"; fi
  echo "WIX=$WIX"; which candle heat light
  # patches checked out with CRLF do not apply with patch --binary
  sed -i 's/\r$//' patches/*.patch
  for f in patches/*.patch; do printf '%s ' $f; file -b $f; done
  rm -rf .build
  make
  echo "make exit=$?"
  echo "== rejects:"; find .build -name '*.rej'
  echo "== patch markers:"
  S=.build/x64/src/sshfs/sshfs.c
  grep -c 'OPENSSH_STDIO_MODE=nonsock' $S; grep -c "'?' == arg\[2\]" $S; grep -c reconnect_delay $S; grep -c reply_timeout $S
  ls -l .build/*/dist/*.msi
  sha256sum .build/*/dist/*.msi
  echo "end $(date)"
} > $LOG 2>&1
touch _claude_build/done
