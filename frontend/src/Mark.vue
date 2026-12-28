<script setup lang="ts">
import { useId } from 'vue'
defineProps<{ hero?: boolean }>()
const id = useId()
</script>
<template>
  <svg :viewBox="hero ? '-37 -17 174 134' : '0 0 100 100'" fill="none" aria-hidden="true" class="logo">
    <defs>
      <linearGradient :id="id" x2=".6" y2="1">
        <stop stop-color="#18b39c"/><stop offset="1" stop-color="#00776f"/>
      </linearGradient>
    </defs>
    <g v-if="hero">
      <ellipse cx="53" cy="94" rx="56" ry="6" fill="#118676" opacity=".11"/>
      <path d="M-16 16q0 10 10 10-10 0-10 10 0-10-10-10 10 0 10-10M115 52q0 6 6 6-6 0-6 6 0-6-6-6 6 0 6-6" fill="#53c5b2"/>
      <path d="M106 1q0 11 11 11-11 0-11 11 0-11-11-11 11 0 11-11" fill="#eeb34a"/>
      <circle cx="-9" cy="66" r="3" fill="#f4c25c"/><circle cx="126" cy="34" r="2.8" fill="#53c5b2"/>
    </g>
    <g :transform="hero ? 'rotate(-6 50 52)' : ''">
      <path d="M5 74V22Q5 11 16 11H36Q41 11 45 16L51 23H83Q95 23 95 35V74Q95 87 82 87H18Q5 87 5 74" fill="#50cbb2"/>
      <g v-if="hero" transform="rotate(11 62 30)">
        <rect x="29" y="4" width="57" height="64" rx="6" fill="#e3fff6" stroke="#99ddcb" stroke-width="2"/>
        <path d="M38 16H60M38 24H75M38 32H65" stroke="#77cbb7" stroke-width="3.5" stroke-linecap="round"/>
      </g>
      <path d="M4 41Q4 32 14 32H37Q41 32 45 29L49 26H87Q97 26 97 37V77Q97 89 85 89H17Q4 89 4 76Z" :fill="'url(#'+id+')'"/>
      <circle cx="48" cy="53" r="15" stroke="white" stroke-width="7"/>
      <path d="M59 64L71 76" stroke="white" stroke-width="8" stroke-linecap="round"/>
    </g>
  </svg>
</template>
