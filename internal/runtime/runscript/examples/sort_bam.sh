#!/bin/bash
#DESC: Sort and index a BAM file
#DEP: samtools/1.22

#NCPU: 8
#MEM: 16G
#TIME: 4h
#NAME: sort-bam
#OUTPUT: sort-bam.log

# condatainer run sort_bam.sh sample.bam
samtools sort -@ "$NCPU" -o "${1%.bam}.sorted.bam" "$1"
samtools index "${1%.bam}.sorted.bam"
