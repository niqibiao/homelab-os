import type { VendorId } from "../types/network";

export interface OuiVendorInfo {
  vendorId: VendorId;
  vendorName: string;
  shortName: string;
  country: string;
  accent: string;
}

const OUI_TABLE: Record<string, OuiVendorInfo> = {
  // Apple
  "F0:18:98": { vendorId: "apple", vendorName: "Apple, Inc.", shortName: "Apple", country: "US", accent: "#94A3B8" },
  "A4:83:E7": { vendorId: "apple", vendorName: "Apple, Inc.", shortName: "Apple", country: "US", accent: "#94A3B8" },
  "3C:22:FB": { vendorId: "apple", vendorName: "Apple, Inc.", shortName: "Apple", country: "US", accent: "#94A3B8" },
  "70:56:81": { vendorId: "apple", vendorName: "Apple, Inc.", shortName: "Apple", country: "US", accent: "#94A3B8" },
  "88:66:5A": { vendorId: "apple", vendorName: "Apple, Inc.", shortName: "Apple", country: "US", accent: "#94A3B8" },
  "8C:26:AA": { vendorId: "apple", vendorName: "Apple TV / HomePod", shortName: "Apple", country: "US", accent: "#94A3B8" },
  "D0:A6:37": { vendorId: "apple", vendorName: "Apple iPhone", shortName: "Apple", country: "US", accent: "#94A3B8" },
  "C8:69:CD": { vendorId: "apple", vendorName: "Apple, Inc.", shortName: "Apple", country: "US", accent: "#94A3B8" },
  "1C:8E:2A": { vendorId: "apple", vendorName: "Apple, Inc.", shortName: "Apple", country: "US", accent: "#94A3B8" },

  // Xiaomi / Redmi / Mijia / Ecosystem
  "50:4F:3B": { vendorId: "xiaomi", vendorName: "Xiaomi Communications (Wi-Fi 7)", shortName: "Xiaomi", country: "CN", accent: "#FF6900" },
  "28:6C:07": { vendorId: "xiaomi", vendorName: "Xiaomi Communications Co.", shortName: "Xiaomi", country: "CN", accent: "#FF6900" },
  "64:90:C1": { vendorId: "xiaomi", vendorName: "Xiaomi IoT / Mijia", shortName: "Xiaomi", country: "CN", accent: "#FF6900" },
  "50:EC:50": { vendorId: "xiaomi", vendorName: "Xiaomi / Redmi", shortName: "Redmi", country: "CN", accent: "#FF6900" },
  "34:B9:8D": { vendorId: "xiaomi", vendorName: "Xiaomi / Redmi", shortName: "Redmi", country: "CN", accent: "#FF6900" },
  "70:C9:12": { vendorId: "xiaomi", vendorName: "Xiaomi TV (MiTV)", shortName: "Xiaomi", country: "CN", accent: "#FF6900" },
  "58:EA:1F": { vendorId: "xiaomi", vendorName: "Xiaomi AI Soundbox", shortName: "Xiaomi", country: "CN", accent: "#FF6900" },
  "54:EF:44": { vendorId: "xiaomi", vendorName: "Xiaomi / Lumi Smart Home", shortName: "Xiaomi", country: "CN", accent: "#FF6900" },
  "D4:DA:21": { vendorId: "xiaomi", vendorName: "Xiaomi AI Soundbox", shortName: "Xiaomi", country: "CN", accent: "#FF6900" },
  "B8:88:80": { vendorId: "xiaomi", vendorName: "Chuangmi / Xiaomi Camera", shortName: "Chuangmi", country: "CN", accent: "#FF6900" },
  "B0:4A:39": { vendorId: "xiaomi", vendorName: "Roborock Technology", shortName: "Roborock", country: "CN", accent: "#FF6900" },
  "E8:4A:54": { vendorId: "xiaomi", vendorName: "Yeelight / Mijia IoT", shortName: "Yeelight", country: "CN", accent: "#FF6900" },
  "84:46:93": { vendorId: "xiaomi", vendorName: "Xiaomi / Yunmi IoT", shortName: "Mijia", country: "CN", accent: "#FF6900" },
  "DC:ED:83": { vendorId: "xiaomi", vendorName: "Yunmi / Mijia IoT", shortName: "Yunmi", country: "CN", accent: "#FF6900" },
  "14:D8:81": { vendorId: "xiaomi", vendorName: "Xiaomi Mijia IoT", shortName: "Mijia", country: "CN", accent: "#FF6900" },
  "C4:93:BB": { vendorId: "xiaomi", vendorName: "Xiaomi Mijia IoT", shortName: "Mijia", country: "CN", accent: "#FF6900" },
  "AC:8C:46": { vendorId: "xiaomi", vendorName: "Xiaomi Mijia Kitchen", shortName: "Mijia", country: "CN", accent: "#FF6900" },
  "8C:D0:B2": { vendorId: "xiaomi", vendorName: "Xiaomi Mijia Lighting", shortName: "Mijia", country: "CN", accent: "#FF6900" },
  "C8:5C:CC": { vendorId: "xiaomi", vendorName: "Aqara / Lumi United", shortName: "Aqara", country: "CN", accent: "#FF6900" },
  "E4:AA:EC": { vendorId: "xiaomi", vendorName: "Hualai / Mijia IoT", shortName: "Mijia", country: "CN", accent: "#FF6900" },
  "E4:FE:43": { vendorId: "xiaomi", vendorName: "Xiaomi Mijia Fan", shortName: "Mijia", country: "CN", accent: "#FF6900" },
  "1C:EA:AC": { vendorId: "xiaomi", vendorName: "Xiaomi Mijia Fan", shortName: "Mijia", country: "CN", accent: "#FF6900" },
  "E4:1B:43": { vendorId: "xiaomi", vendorName: "Xiaomi Mijia Fan", shortName: "Mijia", country: "CN", accent: "#FF6900" },

  // Huawei

  // Appliances & PC / Network
  "AC:72:DD": { vendorId: "midea", vendorName: "Midea Group Smart Home", shortName: "Midea", country: "CN", accent: "#0092D8" },
  "BC:04:35": { vendorId: "toshiba", vendorName: "Toshiba / Midea Appliance", shortName: "Toshiba", country: "JP", accent: "#E60012" },
  "00:E0:4C": { vendorId: "realtek", vendorName: "Realtek USB-C / 2.5GbE", shortName: "Realtek", country: "TW", accent: "#00A4EF" },
  "14:B5:CD": { vendorId: "microsoft", vendorName: "Windows Laptop", shortName: "Windows", country: "US", accent: "#00A4EF" },
  "00:E0:B4": { vendorId: "intel", vendorName: "BKHD H31XF-N150", shortName: "BKHD", country: "CN", accent: "#006FFF" },
  "00:15:5D": { vendorId: "microsoft", vendorName: "Microsoft / Windows PC", shortName: "Windows", country: "US", accent: "#00A4EF" },
  "98:E0:D9": { vendorId: "sony", vendorName: "Sony Corporation", shortName: "Sony", country: "JP", accent: "#38BDF8" },
  "00:1B:21": { vendorId: "intel", vendorName: "Intel Corporate (I226-V)", shortName: "Intel", country: "US", accent: "#0071C5" },
  "38:54:39": { vendorId: "xgimi", vendorName: "极米科技 XGIMI (智能投影)", shortName: "XGIMI", country: "CN", accent: "#0EA5E9" },
  "CC:D8:43": { vendorId: "xiaomi", vendorName: "小米米家智能摄像机", shortName: "Mijia", country: "CN", accent: "#FF6900" },
  "CC:B5:D1": { vendorId: "xiaomi", vendorName: "Xiaomi / Mijia IoT", shortName: "Mijia", country: "CN", accent: "#FF6900" },
  "D4:43:8A": { vendorId: "xiaomi", vendorName: "Xiaomi / MiBT IoT", shortName: "Mijia", country: "CN", accent: "#FF6900" },
  "34:29:EF": { vendorId: "haier", vendorName: "Qingdao Haier Technology", shortName: "Haier", country: "CN", accent: "#005AAA" },
  "60:18:03": { vendorId: "daikin", vendorName: "Daikin Air-conditioning", shortName: "Daikin", country: "JP", accent: "#0097E0" },
  "70:86:CE": { vendorId: "midea", vendorName: "GD Midea Air-Conditioning", shortName: "Midea", country: "CN", accent: "#0092D8" },
  "CC:50:E3": { vendorId: "espressif", vendorName: "Espressif Inc.", shortName: "Espressif", country: "CN", accent: "#E7352C" },
  "1C:2F:A2": { vendorId: "cvte", vendorName: "Guangzhou Shiyuan Electronic", shortName: "CVTE", country: "CN", accent: "#2563EB" },
  "FC:CD:2F": { vendorId: "xmitech", vendorName: "XMitech", shortName: "XMitech", country: "CN", accent: "#64748B" },
  "4C:A9:19": { vendorId: "tuya", vendorName: "涂鸦智能 Tuya Smart IoT", shortName: "Tuya", country: "CN", accent: "#F97316" },
};

export function resolveMacVendor(mac: string): OuiVendorInfo {
  const prefix = mac.toUpperCase().replace(/-/g, ":").slice(0, 8);
  return (
    OUI_TABLE[prefix] ?? {
      vendorId: "unknown",
      vendorName: "IEEE 802.3 / 802.11 Device",
      shortName: "Generic",
      country: "--",
      accent: "#64748B",
    }
  );
}
