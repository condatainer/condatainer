#!/bin/bash
#DESC: Quantify paired reads with Salmon
#DEP: salmon/2.7.0
#SLOT: index default=human env=SALMON_INDEX_DIR desc='Salmon index' \
#   choices=human=grch38/salmon/2.7.0/gencode47-k31,\
#           mouse=grcm39/salmon/2.7.0/gencodeM36-k31

#NCPU: 8
#MEM: 24G slot.index=grch38  ## for the human index
#MEM: 16G                    ## for any other
#TIME: 4h

# condatainer run quant.sh sample1
# condatainer run --slot index=mouse quant.sh sample1
salmon quant -p "$NCPU" -i "$SALMON_INDEX_DIR" -l A \
    -1 "$1"_R1.fq.gz -2 "$1"_R2.fq.gz -o quant/"$1"
