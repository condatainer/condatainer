#!/bin/bash
#DESC: Command-line JSON processor {{version}}
#URL: https://jqlang.org
#LICENSE: MIT
#REDISTRIBUTE: yes
#TARGET: jq/{{version}}
#PH: version values=1.8.1,1.7.1 default=1.8.1
#INPUT: jq arch=amd64 url=https://github.com/jqlang/jq/releases/download/jq-{{version}}/jq-linux-amd64
#INPUT: jq arch=arm64 url=https://github.com/jqlang/jq/releases/download/jq-{{version}}/jq-linux-arm64
#TEST: jq --version

mkdir -p "$CNT_BUILD_PREFIX/bin"
install -m 755 "$CNT_BUILD_INPUT_jq" "$CNT_BUILD_PREFIX/bin/jq"
