#!/bin/bash
#DESC: Salmon index, GENCODE {{release}}, k={{kmer}}
#TARGET: myproj/salmon/gencode{{release}}-k{{kmer}}
#PH: release values=47..49 default=49
#PH: kmer values=31,21,* default=31
#DEP: salmon/2.7.0
#INPUT: transcripts arch=noarch \
#   url=https://ftp.ebi.ac.uk/pub/databases/gencode/Gencode_human/release_{{release}}/gencode.v{{release}}.transcripts.fa.gz
#ENV: SALMON_INDEX_DIR value={prefix} desc='Salmon index, GENCODE {{release}}'

#NCPU: 16
#MEM: 24G
#TIME: 2h

#TEST: test -n "$(ls -A "$SALMON_INDEX_DIR")"

salmon index -p "$NCPU" -t "$CNT_BUILD_INPUT_transcripts" -k {{kmer}} -i "$CNT_BUILD_PREFIX" --gencode
